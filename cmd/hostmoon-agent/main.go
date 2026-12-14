package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa87"
	"github.com/hashicorp/yamux"

	"hostmoon/internal/agent/collector"
	"hostmoon/internal/agent/directssh"
	"hostmoon/internal/agent/executor"
	"hostmoon/internal/agent/lifecycle"
	// hm:if network
	"hostmoon/internal/agent/netprobe"
	// hm:end
	"hostmoon/internal/agent/relay"
	"hostmoon/modules"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

// Version 通过构建期 -ldflags "-X main.Version=..." 注入。
var Version = modules.Version

const (
	certCheckInterval = 6 * time.Hour
	certRenewBefore   = 30 * 24 * time.Hour
	certRotateMinGap  = 1 * time.Hour
)

// 控制面拨号、TLS 握手与心跳容错参数（包内测试可覆写以确定性验证防假死逻辑）。
var (
	controlDialTimeout       = 12 * time.Second
	controlHandshakeTimeout  = 15 * time.Second
	controlHeartbeatInterval = 15 * time.Second
	controlHeartbeatTimeout  = 10 * time.Second
	controlHeartbeatMaxFails = 3
)

func main() {
	lifecycle.Version = Version
	if len(os.Args) < 2 {
		fmt.Printf("HostMoon Agent %s (%s/%s)\nUsage: hostmoon-agent <install|run|policy|uninstall|version|modules>\n", Version, runtime.GOOS, runtime.GOARCH)
		os.Exit(1)
	}
	sub := os.Args[1]
	switch sub {
	case "version":
		fmt.Printf("hostmoon-agent %s %s/%s\n", Version, runtime.GOOS, runtime.GOARCH)
	case "modules", "--modules":
		fmt.Println(modules.Agent())
	case "install":
		cmdInstall(os.Args[2:])
	case "run":
		cmdRun(os.Args[2:])
	case "policy":
		cmdPolicy(os.Args[2:])
	case "_ssh-exec":
		cmdInternalSSHExec(os.Args[2:])
	case "_sftp-serve":
		cmdInternalSFTPServe(os.Args[2:])
	case "uninstall":
		cmdUninstall(os.Args[2:])
	case "_uninstall":
		cmdUninstallJob(os.Args[2:])
	default:
		for _, mod := range agentModules {
			if command := mod.commands[sub]; command != nil {
				command(os.Args[2:])
				return
			}
		}
		log.Fatalf("unknown subcommand: %s", sub)
	}
}

func cmdInstall(args []string) {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	control := fs.String("control", "", "control plane mTLS addr (host:port)")
	token := fs.String("token", "", "one-time bootstrap token")
	caPin := fs.String("ca-pin", "", "expected root CA sha256 pin")
	dataDir := fs.String("data-dir", "/etc/hostmoon-agent", "local agent data dir")
	profile := fs.String("profile", "", "module profile upper bound: full | ops-lite | monitor-only (empty = follow server)")
	noInbound := fs.Bool("no-inbound", false, "disable inbound mTLS listener (pure outbound NAT mode)")
	listenPort := fs.Int("listen-port", 0, "custom inbound mTLS port")
	advertiseAddr := fs.String("advertise-addr", "", "custom external NAT host:port")
	noService := fs.Bool("no-service", false, "skip systemd/launchd installation")
	foreground := fs.Bool("foreground", false, "run agent in foreground immediately after enroll")
	_ = fs.Parse(args)

	cfg, err := lifecycle.EnrollAndInstall(lifecycle.InstallOpts{
		ControlAddr:   *control,
		Token:         *token,
		CAPin:         *caPin,
		DataDir:       *dataDir,
		Profile:       model.AgentProfile(*profile),
		NoInbound:     *noInbound,
		ListenPort:    *listenPort,
		AdvertiseAddr: *advertiseAddr,
		NoService:     *noService || *foreground,
		AgentVersion:  Version,
	})
	if err != nil {
		log.Fatalf("[HostMoon] 安装失败: %v", err)
	}
	log.Printf("[HostMoon] 节点注册成功! host_id=%s inst_id=%s profile=%s inbound=%v", cfg.HostID, cfg.InstallationID, cfg.Profile, cfg.Inbound.Enabled)
	if *foreground {
		runDaemon(*dataDir)
	}
}

func cmdUninstall(args []string) {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	dataDir := fs.String("data-dir", "/etc/hostmoon-agent", "local agent data dir")
	purge := fs.Bool("purge", true, "remove config, certs and binary completely")
	_ = fs.Parse(args)
	if err := lifecycle.Uninstall(*dataDir, *purge); err != nil {
		log.Fatalf("[HostMoon] 卸载失败: %v", err)
	}
	if *purge {
		log.Println("[HostMoon] Agent 已彻底卸载清理完毕。")
	} else {
		log.Println("[HostMoon] Agent 已移除服务，保留配置和程序。")
	}
}

func cmdRun(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dataDir := fs.String("data-dir", "/etc/hostmoon-agent", "local agent data dir")
	_ = fs.Parse(args)
	runDaemon(*dataDir)
}

type workerHandle struct {
	hash   string
	gen    uint64
	ctx    context.Context
	cancel context.CancelFunc
}

func (w *workerHandle) running(gen uint64) bool {
	return w != nil && w.gen == gen && w.ctx.Err() == nil
}

type agentRuntime struct {
	ingest  model.AgentIngestStats // guarded by mu
	dataDir string
	cfg     *lifecycle.LocalConfig
	policy  *lifecycle.LocalPolicy
	coll    collector.Collector
	execEng *executor.Executor
	inbound *relay.InboundServer
	sshSrv  *directssh.Server

	mu                sync.RWMutex
	tlsCfg            *tls.Config
	pqPriv            *mldsa87.PrivateKey
	pqPubB64          string
	appliedCfgV       int64
	appliedDigest     string
	inboundError      string
	sshError          string
	policySig         string
	clockOffsetMs     int64
	desiredCfg        *protocol.DesiredConfigMsg
	metricSeq         uint64
	ctrlGen           uint64
	ctrlDone          <-chan struct{}
	streamID          string
	sess              *yamux.Session
	metricsW          *workerHandle
	lastRotatedAt     time.Time
	smoothReconnect   bool
	draining          bool
	inFlightTransfers int
	drainResetTimer   *time.Timer
	upgradeMu         sync.Mutex
	restartPath       string // guarded by upgradeMu
	uninstalling      bool   // guarded by upgradeMu

	// hm:if network
	netEng *netprobe.Engine
	networkRuntime
	// hm:end
}

func runDaemon(dataDir string) {
	cfg, tlsCfg, err := lifecycle.LoadLocalConfig(dataDir)
	if err != nil {
		log.Fatalf("[agent] load config failed: %v", err)
	}
	policy, err := lifecycle.LoadLocalPolicy(dataDir, cfg)
	if err != nil {
		log.Fatalf("[agent] load policy failed: %v", err)
	}
	// 启动时即以本地 policy.json 裁剪能力边界
	cfg.Modules = lifecycle.ClampModules(cfg.Modules, policy)
	cfg.Inbound = lifecycle.ClampInbound(cfg.Inbound, policy)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	execEng := executor.New(cfg.ControlAddr, dataDir, tlsCfg)
	sshHostKey, err := directssh.LoadOrCreateHostKey(dataDir)
	if err != nil {
		log.Fatalf("[agent] load/create ssh host key failed: %v", err)
	}
	pqPriv, pqPub, err := pki.LoadOrInitMLDSA87(filepath.Join(dataDir, "agent-identity.mldsa87.seed"))
	if err != nil {
		log.Fatalf("[agent] load/init ML-DSA-87 identity key failed: %v", err)
	}
	launcherPath, _ := os.Executable()
	if realPath, rerr := filepath.EvalSymlinks(launcherPath); rerr == nil && realPath != "" {
		launcherPath = realPath
	}

	rt := &agentRuntime{
		dataDir:   dataDir,
		cfg:       cfg,
		policy:    policy,
		policySig: policyFileSignature(dataDir),
		tlsCfg:    tlsCfg,
		pqPriv:    pqPriv,
		pqPubB64:  pki.EncodeMLDSA87PublicKey(pqPub),
		coll:      collector.New(),
		execEng:   execEng,
		streamID:  fmt.Sprintf("st_%d", time.Now().UTC().UnixNano()),
	}
	sshSrv, err := directssh.NewServer(directssh.Config{
		HostID:       cfg.HostID,
		InstID:       cfg.InstallationID,
		HostKey:      sshHostKey,
		Control:      &sshControlBridge{rt: rt},
		LauncherPath: launcherPath,
	})
	if err != nil {
		log.Fatalf("[agent] init directssh server failed: %v", err)
	}
	rt.sshSrv = sshSrv
	rt.inbound = relay.NewInboundServer(tlsCfg, cfg.RelaySignPubB64, func(conn net.Conn, peer pki.PeerIdentity) {
		// P1-2：monitor-only 等禁用 Ops 的节点物理拒绝直连文件写入入口
		if !rt.isOpsAllowed() {
			_ = conn.Close()
			return
		}
		execEng.HandleDirectDataConn(conn, peer)
	})
	rt.inbound.SetLocalHostID(cfg.HostID)
	rt.inbound.SetRelayPQPubKey(cfg.RelayPQPubB64)
	rt.inbound.SetSSHHandler(rt.sshSrv)
	for _, mod := range agentModules {
		if mod.start != nil {
			mod.start(rt, ctx)
		}
	}
	defer rt.stopModules(false)

	// 若安装时已启用自定义入站端口，立即尝试绑定；失败只记错误绝不阻塞主循环或监控启动（A-01）
	if cfg.Inbound.Enabled && (cfg.Inbound.ListenPort > 0 || cfg.Inbound.ListenAddr != "") {
		rt.mu.Lock()
		inbErr, sshErr, _ := rt.reconcileInboundAndSSHLocked(cfg.Modules, cfg.Inbound, cfg.Inbound, model.DefaultSSHTargetUser, cfg.RelaySignPubB64, nil)
		rt.inboundError = inbErr
		rt.sshError = sshErr
		rt.mu.Unlock()
		if inbErr != "" {
			log.Printf("[agent] initial inbound listen error (monitoring unaffected): %v", inbErr)
		}
		if sshErr != "" {
			log.Printf("[agent] initial directssh notice: %v", sshErr)
		}
	}
	defer rt.sshSrv.Stop()
	defer rt.inbound.Stop()

	backoff := 1 * time.Second
	for {
		if ctx.Err() != nil {
			rt.stopAllWorkers()
			return
		}
		connStart := time.Now()
		established, err := rt.connectAndServe(ctx)
		if ctx.Err() != nil {
			rt.stopAllWorkers()
			return
		}
		if rt.consumeSmoothReconnect() {
			log.Printf("[agent] reconnecting immediately with rotated certificate")
			backoff = 1 * time.Second
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
				rt.stopAllWorkers()
				return
			}
			continue
		}
		// A-09 / A-23：会话成功握手并稳定运行后复位指数退避，且加入随机抖动防止集群惊群
		if established && time.Since(connStart) >= 15*time.Second {
			backoff = 1 * time.Second
		}
		wait := jitterDuration(backoff, 0.25)
		log.Printf("[agent] control session ended (%v), reconnecting in %s...", err, wait.Round(time.Millisecond))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			rt.stopAllWorkers()
			return
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func (rt *agentRuntime) connectAndServe(ctx context.Context) (established bool, err error) {
	rt.mu.RLock()
	baseTLS := rt.tlsCfg
	rt.mu.RUnlock()

	dialCfg := pki.EnforcePostQuantumTLS(baseTLS.Clone())
	dialCfg.NextProtos = []string{protocol.ALPNControl}
	// P0-C：常规控制连接强制校验后量子 TLS 1.3 与对端证书控制面角色 URI SAN (hostmoon://control/gateway)，杜绝降级与节点冒充控制面
	dialCfg.VerifyConnection = verifyControlServerConnection

	dialCtx, dialCancel := context.WithTimeout(ctx, controlDialTimeout)
	raw, err := (&net.Dialer{
		Timeout:   controlDialTimeout,
		KeepAlive: 15 * time.Second,
	}).DialContext(dialCtx, "tcp", rt.cfg.ControlAddr)
	dialCancel()
	if err != nil {
		return false, err
	}

	// TLS 握手必须绑定独立硬超时与底层 Deadline，防止 NAT 静默黑洞导致重连主循环永久挂死
	tc := tls.Client(raw, dialCfg)
	hsCtx, hsCancel := context.WithTimeout(ctx, controlHandshakeTimeout)
	_ = raw.SetDeadline(time.Now().Add(controlHandshakeTimeout))
	err = tc.HandshakeContext(hsCtx)
	hsCancel()
	if err != nil {
		_ = raw.Close()
		return false, fmt.Errorf("control tls handshake: %w", err)
	}
	_ = raw.SetDeadline(time.Time{})

	if err := verifyControlServerConnection(tc.ConnectionState()); err != nil {
		_ = tc.Close()
		return false, err
	}
	tlsBinding, err := pki.ExportTLSChannelBinding(tc.ConnectionState())
	if err != nil {
		_ = tc.Close()
		return false, fmt.Errorf("export CNSA 2.0 channel binding: %w", err)
	}

	ycfg := yamux.DefaultConfig()
	ycfg.MaxStreamWindowSize = 4 << 20
	ycfg.EnableKeepAlive = true
	ycfg.KeepAliveInterval = 15 * time.Second
	ycfg.ConnectionWriteTimeout = 15 * time.Second
	ycfg.StreamOpenTimeout = 20 * time.Second
	ycfg.StreamCloseTimeout = 30 * time.Second
	ycfg.LogOutput = io.Discard
	sess, err := yamux.Client(tc, ycfg)
	if err != nil {
		_ = tc.Close()
		return false, err
	}
	defer sess.Close()

	// 修复 A-09：收到 SIGTERM/SIGINT 时立即关闭控制会话唤醒阻塞的 sess.Accept()，避免卡死 90 秒被 SIGKILL
	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()
	go func() {
		<-sessCtx.Done()
		_ = sess.Close()
	}()

	rt.mu.Lock()
	rt.sess = sess
	rt.ctrlGen++
	rt.ctrlDone = sessCtx.Done()
	curGen := rt.ctrlGen
	rt.reloadPolicyIfChangedLocked(true)
	sshSnap := rt.snapshotSSHStatusLocked()
	rt.mu.Unlock()
	if rt.sshSrv != nil {
		rt.sshSrv.SetControlSession(curGen)
	}
	defer func() {
		// 先撤销本代所有子流，再在同一临界区撤掉采集句柄与配置摘要。
		// 已解帧但尚未拿到锁的旧配置不能在清理后重新挂入 worker。
		sessCancel()
		rt.mu.Lock()
		if rt.sess != sess || rt.ctrlGen != curGen {
			rt.mu.Unlock()
			return
		}
		rt.sess = nil
		rt.ctrlDone = nil
		rt.stopAllWorkersLocked()
		rt.mu.Unlock()
		// hm:if network
		if rt.bwEng != nil {
			rt.bwEng.CancelAll()
		}
		// hm:end
		if rt.sshSrv != nil {
			rt.sshSrv.OnControlDisconnected()
		}
	}()

	// 1. 发送 Hello（含 CNSA 2.0 ML-DSA-87 隧道频道绑定证明、硬件与网络能力、SSH 公钥及本机策略状态）
	caps := rt.coll.ProbeCapabilities(Version)
	caps.BuildModules = strings.Split(modules.Agent(), ",")
	for _, mod := range agentModules {
		if mod.describe != nil {
			mod.describe(rt, &caps)
		}
	}
	hello := protocol.HelloMsg{
		UninstallReceipts:  rt.pqPriv != nil,
		HostID:             rt.cfg.HostID,
		InstallationID:     rt.cfg.InstallationID,
		AgentVersion:       Version,
		AppliedConfigV:     rt.getAppliedV(),
		Capabilities:       caps,
		SSHHostPubKey:      sshSnap.HostPubKey,
		SSHHostKeyFP:       sshSnap.HostKeyFP,
		SSHListening:       sshSnap.Listening,
		SSHActualMode:      sshSnap.ActualMode,
		SSHError:           sshSnap.Error,
		PolicyAllowInbound: sshSnap.PolicyAllowInbound,
		PolicyAllowOps:     sshSnap.PolicyAllowOps,
		PolicySource:       sshSnap.PolicySource,
	}
	if rt.pqPriv != nil {
		agentPayload := pki.BuildChannelBindingPayload("agent", rt.cfg.HostID, rt.cfg.InstallationID, tlsBinding)
		sigB64, serr := pki.SignMLDSA87Base64(rt.pqPriv, pki.MLDSA87CtxChannelBinding, agentPayload)
		if serr != nil {
			return false, fmt.Errorf("sign ML-DSA-87 channel binding: %w", serr)
		}
		hello.PQIdentityPubB64 = rt.pqPubB64
		hello.PQBindingSigB64 = sigB64
		if err := rt.sendHelloAndVerifyControlPQ(sess, hello, tlsBinding); err != nil {
			return false, err
		}
	} else {
		if err := rt.sendOneShot(sess, protocol.MsgHello, hello); err != nil {
			return false, err
		}
	}
	established = true

	// 2. 启动持久心跳循环（每 15s，携带 appliedDigest 自愈）与证书 90 天自动续签检查（每 6h，O-04）
	go rt.heartbeatLoop(sessCtx, sess)
	go rt.certRotationLoop(sessCtx, sess)

	// 3. 接收控制面主动发起的子流（配置下发 / 执行命令 / 取消 / 执行补收 / 传输 / 传输取消 / 传输对账 / 即时诊断 / 自卸载）
	for {
		stream, err := sess.Accept()
		if err != nil {
			return established, err
		}
		go rt.handleServerStream(sessCtx, stream)
	}
}

func (rt *agentRuntime) heartbeatLoop(ctx context.Context, sess *yamux.Session) {
	tk := time.NewTicker(controlHeartbeatInterval)
	defer tk.Stop()
	mismatchStreak := 0
	failStreak := 0
	recordFailure := func(reason error) bool {
		failStreak++
		if failStreak >= controlHeartbeatMaxFails {
			log.Printf("[agent] heartbeat failed %d consecutive times (last=%v), closing stale control session to reconnect", failStreak, reason)
			_ = sess.Close()
			return true
		}
		return false
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			st, err := sess.Open()
			if err != nil {
				if sess.IsClosed() || ctx.Err() != nil {
					return
				}
				if recordFailure(err) {
					return
				}
				continue
			}
			_ = st.SetDeadline(time.Now().Add(controlHeartbeatTimeout))
			sentMs := time.Now().UTC().UnixMilli()
			appliedV, appliedDigest := rt.getAppliedState()
			// 若本机 policy.json 被 CLI (policy enable-inbound) 原地更新，立即上报最新策略给控制面
			if rt.reloadPolicyIfChanged() {
				rt.mu.RLock()
				rep := rt.buildReportedConfigMsgLocked(true, "")
				rt.mu.RUnlock()
				_ = rt.sendOneShot(sess, protocol.MsgReportedConfig, rep)
			}
			activeSSH := 0
			if rt.sshSrv != nil {
				activeSSH = rt.sshSrv.ActiveSessionCount()
			}
			hb := protocol.HeartbeatMsg{
				TimestampMs:    sentMs,
				AppliedConfigV: appliedV,
				AppliedDigest:  appliedDigest,
				ActiveRelays:   rt.inbound.TotalRelays(),
				ActiveSSH:      activeSSH,
			}
			rt.mu.RLock()
			ingest := rt.ingest
			hb.Ingest = &ingest
			// hm:if network
			if rt.netProbeW != nil {
				hb.ProbeSchedule = rt.probeSchedule
			}
			// hm:end
			rt.mu.RUnlock()
			if err := protocol.WriteJSONFrame(st, protocol.MsgHeartbeat, hb); err != nil {
				_ = st.Close()
				if recordFailure(err) {
					return
				}
				continue
			}
			typ, payload, err := protocol.ReadFrame(st)
			_ = st.Close()
			if err != nil || typ != protocol.MsgHeartbeatAck {
				if err == nil {
					err = fmt.Errorf("unexpected heartbeat reply type=%d", typ)
				}
				if recordFailure(err) {
					return
				}
				continue
			}
			var ack protocol.HeartbeatAck
			if err := json.Unmarshal(payload, &ack); err != nil {
				if recordFailure(err) {
					return
				}
				continue
			}
			failStreak = 0
			if ack.ServerTimeMs > 0 {
				nowMs := time.Now().UTC().UnixMilli()
				rt.mu.Lock()
				rt.clockOffsetMs = nowMs - ack.ServerTimeMs
				rt.mu.Unlock()
			}
			// O-11：检测 DesiredDigest 与本地 appliedDigest 不一致，立即请求同步或重建会话消除静默黑屏
			needSync := (ack.DesiredDigest != "" && ack.DesiredDigest != appliedDigest) ||
				(ack.DesiredConfigV > 0 && ack.DesiredConfigV > appliedV)
			if needSync {
				mismatchStreak++
				// 上报当前已应用摘要/版本及完整 SSH/Policy 状态提示控制面补推配置
				rt.mu.RLock()
				rep := rt.buildReportedConfigMsgLocked(false, "digest_mismatch_resync_requested")
				rt.mu.RUnlock()
				_ = rt.sendOneShot(sess, protocol.MsgReportedConfig, rep)
				if mismatchStreak >= 2 {
					log.Printf("[agent] config digest mismatch persisted (local=%q desired=%q), reconnecting for resync", appliedDigest, ack.DesiredDigest)
					rt.requestSmoothReconnect(sess)
					return
				}
			} else {
				mismatchStreak = 0
			}
		}
	}
}

// agentNow 返回用于证书到期判定的当前时间；支持 HOSTMOON_CERT_NOW_OFFSET_DAYS 环境变量推进假时钟以便 80 天自动续签验收（O-04）。
func agentNow() time.Time {
	now := time.Now().UTC()
	if raw := strings.TrimSpace(os.Getenv("HOSTMOON_CERT_NOW_OFFSET_DAYS")); raw != "" {
		if days, err := strconv.ParseFloat(raw, 64); err == nil && days != 0 {
			now = now.Add(time.Duration(days * float64(24*time.Hour)))
		}
	}
	return now
}

// certRotationLoop 每 6 小时检查本地 agent.crt 剩余有效期；不足 30 天时带抖动向控制面申请续签并原子换证平滑重连（O-04）。
func (rt *agentRuntime) certRotationLoop(ctx context.Context, sess *yamux.Session) {
	checkAndRotate := func() bool {
		rt.mu.RLock()
		lastRot := rt.lastRotatedAt
		rt.mu.RUnlock()
		if !lastRot.IsZero() && time.Since(lastRot) < certRotateMinGap {
			return false
		}

		notAfter, err := lifecycle.LoadAgentCertExpiry(rt.dataDir)
		if err != nil {
			log.Printf("[agent] check cert expiry failed: %v", err)
			return false
		}
		remaining := notAfter.Sub(agentNow())
		if remaining >= certRenewBefore {
			return false
		}

		// 带随机抖动，防止同日批量安装的节点同时发起续签冲击控制面；假时钟验收或临期（<7天）则极短抖动快速触发
		var jitter time.Duration
		if strings.TrimSpace(os.Getenv("HOSTMOON_CERT_NOW_OFFSET_DAYS")) != "" || remaining < 7*24*time.Hour {
			jitter = randomDurationUpTo(200 * time.Millisecond)
		} else {
			jitter = randomDurationUpTo(5 * time.Minute)
		}
		if jitter > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(jitter):
			}
		}

		log.Printf("[agent] certificate expires in %.1f days (<30d), requesting automatic rotation", remaining.Hours()/24.0)
		csrPEM, err := lifecycle.GenerateRenewalCSR(rt.dataDir, rt.cfg.HostID)
		if err != nil {
			log.Printf("[agent] generate renewal CSR failed: %v", err)
			return false
		}

		st, err := sess.Open()
		if err != nil {
			return false
		}
		_ = st.SetDeadline(time.Now().Add(20 * time.Second))
		if err := protocol.WriteJSONFrame(st, protocol.MsgRotateCertReq, protocol.RotateCertReq{
			CSRPEM: string(csrPEM),
		}); err != nil {
			_ = st.Close()
			log.Printf("[agent] send MsgRotateCertReq failed: %v", err)
			return false
		}
		typ, payload, err := protocol.ReadFrame(st)
		_ = st.Close()
		if err != nil || typ != protocol.MsgRotateCertRes {
			log.Printf("[agent] read MsgRotateCertRes failed: typ=%d err=%v", typ, err)
			return false
		}
		var resp protocol.RotateCertResp
		if err := json.Unmarshal(payload, &resp); err != nil || !resp.OK || resp.CertChainPEM == "" {
			log.Printf("[agent] certificate rotation rejected: err=%v msg=%q", err, resp.Error)
			return false
		}

		// 原子替换 agent.crt（校验私钥匹配 -> write temp -> fsync -> rename）
		if err := lifecycle.SaveAgentCertAtomic(rt.dataDir, []byte(resp.CertChainPEM)); err != nil {
			log.Printf("[agent] save rotated cert failed: %v", err)
			return false
		}
		newTLS, err := lifecycle.LoadTLSConfig(rt.dataDir, rt.cfg.ControlAddr)
		if err != nil {
			log.Printf("[agent] reload TLS config after rotation failed: %v", err)
			return false
		}

		rt.mu.Lock()
		rt.tlsCfg = newTLS
		rt.lastRotatedAt = time.Now()
		rt.mu.Unlock()

		rt.execEng.UpdateTLSConfig(newTLS)
		// hm:if network
		rt.netEng.UpdateTLSConfig(newTLS)
		// hm:end
		rt.inbound.UpdateTLSConfig(newTLS)

		log.Printf("[agent] certificate rotated atomically; triggering smooth reconnect to activate new serial")
		rt.requestSmoothReconnect(sess)
		return true
	}

	// 启动建立连接后短暂延迟立即检查一次（便于重启恢复或 80 天假时钟验收快速触发）
	select {
	case <-ctx.Done():
		return
	case <-time.After(300 * time.Millisecond):
	}
	if checkAndRotate() {
		return
	}

	tk := time.NewTicker(certCheckInterval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			if checkAndRotate() {
				return
			}
		}
	}
}

func (rt *agentRuntime) requestSmoothReconnect(sess *yamux.Session) {
	rt.mu.Lock()
	rt.smoothReconnect = true
	rt.mu.Unlock()
	if sess != nil {
		_ = sess.Close()
	}
}

func (rt *agentRuntime) consumeSmoothReconnect() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	v := rt.smoothReconnect
	rt.smoothReconnect = false
	return v
}

func verifyControlServerConnection(cs tls.ConnectionState) error {
	if err := pki.VerifyPostQuantumTLS(cs); err != nil {
		return err
	}
	if len(cs.PeerCertificates) == 0 {
		return errors.New("control plane presented no certificate")
	}
	return pki.VerifyControlServerCert(cs.PeerCertificates[0])
}

func (rt *agentRuntime) isOpsAllowed() bool {
	rt.mu.RLock()
	cfgOps := rt.cfg.Modules.Ops
	pol := rt.policy
	rt.mu.RUnlock()
	if !cfgOps {
		return false
	}
	if pol != nil && !pol.MaxModules.Ops {
		return false
	}
	return true
}

func (rt *agentRuntime) handleServerStream(sessCtx context.Context, stream net.Conn) {
	defer stream.Close()
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return
	}
	switch typ {
	case protocol.MsgDesiredConfig:
		var dcfg protocol.DesiredConfigMsg
		if err := json.Unmarshal(payload, &dcfg); err != nil {
			return
		}
		rep := rt.applyDesiredConfig(sessCtx, &dcfg)
		_ = protocol.WriteJSONFrame(stream, protocol.MsgReportedConfig, rep)

	case protocol.MsgFileOpReq:
		var req protocol.FileOpRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return
		}
		if !rt.isOpsAllowed() {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgFileOpResp, protocol.FileOpResponse{
				Error: "ops module disabled on this agent (local policy)",
			})
			return
		}
		rep := executor.HandleFileOp(req)
		_ = protocol.WriteJSONFrame(stream, protocol.MsgFileOpResp, rep)

	case protocol.MsgExecReq:
		var req protocol.ExecReqMsg
		if err := json.Unmarshal(payload, &req); err != nil {
			return
		}
		// 双重门禁：既检查当前模块配置，也强制核验本地只读 policy.json 上限（边界 1, A-06）
		if !rt.isOpsAllowed() {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgExecResult, protocol.ExecResultMsg{
				RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: "ops module disabled on this agent (local policy)",
			})
			return
		}
		// 修复 O-03 & P1-7：执行器完全独立于 sessCtx，写输出加 2s 写超时并在首次断流后短路，绝不让控制面黑洞阻塞本地脚本
		var writeMu sync.Mutex
		streamDead := false
		res := rt.execEng.RunExec(req, func(stName, data string) {
			writeMu.Lock()
			defer writeMu.Unlock()
			if streamDead {
				return
			}
			_ = stream.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if err := protocol.WriteJSONFrame(stream, protocol.MsgExecOutput, protocol.ExecOutputMsg{
				RunID: req.RunID, AttemptID: req.AttemptID, Stream: stName, Data: data,
			}); err != nil {
				streamDead = true
			}
		})
		writeMu.Lock()
		if !streamDead {
			_ = stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_ = protocol.WriteJSONFrame(stream, protocol.MsgExecResult, res)
		}
		writeMu.Unlock()

	case protocol.MsgExecCancel:
		var c protocol.ExecCancelMsg
		if json.Unmarshal(payload, &c) == nil {
			rt.execEng.Cancel(c.RunID, c.AttemptID)
		}

	case protocol.MsgExecQuery:
		var q protocol.ExecQueryMsg
		if json.Unmarshal(payload, &q) == nil {
			resp := rt.execEng.QueryExec(q.RunID, q.AttemptID)
			_ = protocol.WriteJSONFrame(stream, protocol.MsgExecQueryResp, resp)
		}

	case protocol.MsgTransferInit:
		var initMsg protocol.TransferInitMsg
		if err := json.Unmarshal(payload, &initMsg); err != nil {
			return
		}
		if !rt.isOpsAllowed() {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgTransferReceipt, protocol.TransferReceiptMsg{
				TransferID: initMsg.TransferID, RunID: initMsg.RunID, OK: false, Error: "ops module disabled on this agent (local policy)",
			})
			return
		}
		// P1-7：准入检查与活跃计数登记在同一锁内完成，覆盖至最终回执写出
		if !rt.tryAcquireTransferSlot() {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgTransferReceipt, protocol.TransferReceiptMsg{
				TransferID: initMsg.TransferID, RunID: initMsg.RunID, OK: false, Error: "agent draining for upgrade",
			})
			return
		}
		defer rt.releaseTransferSlot()
		// 传输生命周期与控制会话解耦，每 2s 经控制面子流上报进度（W-12）
		rec := rt.execEng.RunTransfer(initMsg, func(prog protocol.TransferProgressMsg) {
			rt.sendTransferProgress(prog)
		})
		_ = protocol.WriteJSONFrame(stream, protocol.MsgTransferReceipt, rec)

	case protocol.MsgSSHPrepareGrant:
		var req protocol.SSHPrepareGrantMsg
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHPrepareGrantResp, protocol.SSHPrepareGrantRespMsg{
				OK: false, Error: "invalid prepare_grant payload: " + err.Error(),
			})
			return
		}
		rt.reloadPolicyIfChanged()
		if rt.isDraining() {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHPrepareGrantResp, protocol.SSHPrepareGrantRespMsg{
				OK: false, Error: "agent draining for upgrade",
			})
			return
		}
		if rt.sshSrv == nil {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHPrepareGrantResp, protocol.SSHPrepareGrantRespMsg{
				OK: false, Error: "directssh engine unavailable",
			})
			return
		}
		resp := rt.sshSrv.PrepareGrant(req)
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHPrepareGrantResp, resp)

	case protocol.MsgSSHRevoke:
		var req protocol.SSHRevokeMsg
		if err := json.Unmarshal(payload, &req); err != nil {
			return
		}
		if rt.sshSrv == nil {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHRevokeAck, protocol.SSHRevokeAckMsg{
				RevokeID: req.RevokeID, OK: true, IOClosed: true, ProcsReaped: true,
			})
			return
		}
		ack := rt.sshSrv.Revoke(req)
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHRevokeAck, ack)

	case protocol.MsgTransferCancel:
		var c protocol.TransferCancelMsg
		if json.Unmarshal(payload, &c) == nil {
			rt.execEng.CancelTransfer(c.TransferID)
		}

	case protocol.MsgTransferQuery:
		var q protocol.TransferQueryMsg
		if json.Unmarshal(payload, &q) == nil {
			resp := rt.execEng.QueryTransfer(q.TransferID)
			_ = protocol.WriteJSONFrame(stream, protocol.MsgTransferQueryResp, resp)
		}

	case protocol.MsgSelfUninstall:
		var req struct {
			Purge     *bool  `json:"purge"`
			RequestID string `json:"request_id"`
		}
		if json.Unmarshal(payload, &req) != nil || req.Purge == nil || len(req.RequestID) > 128 {
			return
		}
		rt.startUninstall(protocol.SelfUninstallMsg{Purge: *req.Purge, RequestID: req.RequestID})
	case protocol.MsgUpgradeReq:
		var req protocol.UpgradeReqMsg
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = protocol.WriteJSONFrame(stream, protocol.MsgUpgradeResp, protocol.UpgradeRespMsg{
				OK:    false,
				Error: "invalid upgrade payload: " + err.Error(),
			})
			return
		}
		resp := rt.handleUpgradeReq(sessCtx, req)
		_ = stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = protocol.WriteJSONFrame(stream, protocol.MsgUpgradeResp, resp)
		if resp.OK {
			_ = stream.Close()
			if err := rt.restartUpgradedAgent(syscall.Exec); err != nil {
				log.Printf("[agent] 已替换目标版本 %s，重新启动失败，旧进程仍在运行，请手动重启: %v", req.TargetVersion, err)
			}
		}
	default:
		for _, mod := range agentModules {
			if handle := mod.frames[typ]; handle != nil {
				handle(rt, sessCtx, stream, payload)
				return
			}
		}
	}
}

// 直接用新程序替换当前进程，前台运行、systemd 和 launchd 都保留原 PID。
// install --foreground 首次注册参数不能再次执行，重启只读已保存的配置。
func (rt *agentRuntime) restartUpgradedAgent(restart func(string, []string, []string) error) error {
	rt.upgradeMu.Lock()
	defer rt.upgradeMu.Unlock()
	path := rt.restartPath
	if path == "" {
		return errors.New("no staged agent restart")
	}
	err := restart(path, []string{path, "run", "--data-dir", rt.dataDir}, os.Environ())
	rt.restartPath = ""
	rt.setDraining(false)
	return err
}

// handleUpgradeReq 执行原生 Ed25519 验签 + SHA256 校验 + 新二进制自检 + 原子替换（免 SSH，全档位含 monitor-only 通用）。
// 本地单飞互斥、独占临时文件、Origin 校验防 SSRF 与平台自检确保并发与传输安全（P1-02）。
func (rt *agentRuntime) handleUpgradeReq(ctx context.Context, req protocol.UpgradeReqMsg) protocol.UpgradeRespMsg {
	resp := protocol.UpgradeRespMsg{
		PreviousVersion: Version,
		TargetVersion:   req.TargetVersion,
	}
	if !rt.upgradeMu.TryLock() {
		resp.Error = "another upgrade is already in progress on this agent"
		return resp
	}
	defer rt.upgradeMu.Unlock()

	if rt.restartPath != "" || rt.uninstalling {
		resp.Error = "agent restart or uninstall already pending"
		return resp
	}

	wantName := fmt.Sprintf("hostmoon-agent-%s-%s", runtime.GOOS, runtime.GOARCH)
	if strings.TrimSpace(req.BinaryName) != wantName {
		resp.Error = fmt.Sprintf("binary platform mismatch: got %q want %q", req.BinaryName, wantName)
		return resp
	}
	shaHex := strings.ToLower(strings.TrimSpace(req.SHA256Hex))
	if len(shaHex) != 64 {
		resp.Error = "invalid sha256_hex"
		return resp
	}
	rt.mu.RLock()
	relPub := ""
	relPQPub := ""
	if rt.cfg != nil {
		relPub = strings.TrimSpace(rt.cfg.ReleaseSignPub)
		relPQPub = strings.TrimSpace(rt.cfg.ReleasePQPubB64)
	}
	rt.mu.RUnlock()
	if relPub == "" {
		resp.Error = "local release_sign_pub_b64 is empty"
		return resp
	}
	digestBytes := []byte(wantName + ":" + shaHex)
	if !pki.VerifyReleaseDigest(relPub, digestBytes, req.SignatureB64) {
		resp.Error = "release Ed25519 signature verification failed"
		return resp
	}
	// CNSA 2.0：一旦本地已同步控制面 ML-DSA-87 发布公钥，强制校验 NIST FIPS 204 ML-DSA-87 升级包签名
	if relPQPub != "" {
		if !pki.VerifyReleaseDigestMLDSA87(relPQPub, digestBytes, req.PQSignatureB64) {
			resp.Error = "release CNSA 2.0 ML-DSA-87 signature verification failed"
			return resp
		}
	}
	dlURL := strings.TrimSpace(req.DownloadURL)
	parsedURL, err := url.Parse(dlURL)
	if err != nil || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") || parsedURL.Host == "" {
		resp.Error = "invalid download_url"
		return resp
	}
	// 非本地回环强制 HTTPS，防止明文下载或内网 HTTP 探测
	if parsedURL.Scheme == "http" {
		hostOnly := parsedURL.Hostname()
		if hostOnly != "127.0.0.1" && hostOnly != "::1" && hostOnly != "localhost" {
			resp.Error = "download_url must use https for non-loopback hosts"
			return resp
		}
	}
	// 可直接判定不兼容的请求在排空前拒绝，force 只影响原有的排空流程。
	if len(req.TargetModules) > 0 {
		if err := checkRetainedModules(req.TargetModules); err != nil {
			resp.MigrationRequired = errors.Is(err, errModuleMigration)
			resp.Error = err.Error()
			return resp
		}
	}

	// 升级排空 Drain（Ready -> Draining -> Applying -> Restarting）：
	// 存在活跃 SSH / Relay（含待配对）/ 直连与中继传输且 !req.Force 时，停止新准入并短暂等待排空；
	// 仍未清空则返回 Deferred+Draining 及各计数，绝不替换二进制不退出。
	if deferred, activeSSH, activeRelays, activeTransfers := rt.tryDrainBeforeUpgrade(ctx, req.Force, defaultUpgradeDrainWait); deferred {
		resp.OK = false
		resp.Deferred = true
		resp.Draining = true
		resp.ActiveSSH = activeSSH
		resp.ActiveRelays = activeRelays
		resp.ActiveTransfers = activeTransfers
		resp.Message = fmt.Sprintf("升级已延后排空中（active_ssh=%d active_relays=%d active_transfers=%d）", activeSSH, activeRelays, activeTransfers)
		return resp
	}
	// 若后续下载/验签/替换任一步失败，恢复准入避免节点滞留 Draining
	defer func() {
		if !resp.OK {
			rt.setDraining(false)
		}
	}()

	exePath, err := os.Executable()
	if err != nil {
		resp.Error = "resolve executable path: " + err.Error()
		return resp
	}
	if realPath, err := filepath.EvalSymlinks(exePath); err == nil && realPath != "" {
		exePath = realPath
	}

	dlCtx, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		resp.Error = "build download request: " + err.Error()
		return resp
	}
	allowedOrigin := parsedURL.Scheme + "://" + strings.ToLower(parsedURL.Host)
	client := &http.Client{
		Timeout: 80 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			gotOrigin := r.URL.Scheme + "://" + strings.ToLower(r.URL.Host)
			if gotOrigin != allowedOrigin {
				return fmt.Errorf("cross-origin redirect blocked: %s", gotOrigin)
			}
			return nil
		},
	}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		resp.Error = "download agent binary: " + err.Error()
		return resp
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		resp.Error = fmt.Sprintf("download failed: http %d", httpResp.StatusCode)
		return resp
	}

	f, err := os.CreateTemp(filepath.Dir(exePath), ".hostmoon-agent.upgrade.*")
	if err != nil {
		resp.Error = "create staging binary: " + err.Error()
		return resp
	}
	tmpPath := f.Name()
	cleanupTmp := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	const maxBinBytes = 64 << 20
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(httpResp.Body, maxBinBytes+1))
	if err != nil {
		cleanupTmp()
		resp.Error = "save staging binary: " + err.Error()
		return resp
	}
	if n <= 0 || n > maxBinBytes {
		cleanupTmp()
		resp.Error = fmt.Sprintf("unexpected binary size: %d", n)
		return resp
	}
	if err := f.Sync(); err != nil {
		cleanupTmp()
		resp.Error = "sync staging binary: " + err.Error()
		return resp
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		resp.Error = "close staging binary: " + err.Error()
		return resp
	}

	gotHex := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(shaHex)) != 1 {
		_ = os.Remove(tmpPath)
		resp.Error = fmt.Sprintf("sha256 mismatch: got %s want %s", gotHex, shaHex)
		return resp
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		_ = os.Remove(tmpPath)
		resp.Error = "chmod staging binary: " + err.Error()
		return resp
	}

	// 新二进制冒烟自检：精确校验可执行名、目标版本号（若指定）与当前 OS/Arch，防错包/降级/错架构变砖
	chkCtx, chkCancel := context.WithTimeout(ctx, 8*time.Second)
	defer chkCancel()
	out, err := exec.CommandContext(chkCtx, tmpPath, "version").CombinedOutput()
	outStr := strings.TrimSpace(string(out))
	wantPlat := runtime.GOOS + "/" + runtime.GOARCH
	wantVer := strings.TrimSpace(req.TargetVersion)
	fields := strings.Fields(outStr)
	verMatched := len(fields) >= 3 && fields[0] == "hostmoon-agent" && fields[2] == wantPlat && (wantVer == "" || fields[1] == wantVer)
	if err != nil || !verMatched {
		_ = os.Remove(tmpPath)
		resp.Error = fmt.Sprintf("staging binary smoke check failed: err=%v got=%q want_ver=%q want_plat=%q", err, outStr, wantVer, wantPlat)
		return resp
	}
	if err := checkStagedModules(chkCtx, tmpPath, fields[1], req.TargetModules); err != nil {
		_ = os.Remove(tmpPath)
		resp.MigrationRequired = errors.Is(err, errModuleMigration)
		resp.Error = err.Error()
		return resp
	}

	if err := ctx.Err(); err != nil {
		_ = os.Remove(tmpPath)
		resp.Error = err.Error()
		return resp
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		_ = os.Remove(tmpPath)
		resp.Error = "atomic replace binary: " + err.Error()
		return resp
	}

	rt.restartPath = exePath
	resp.OK = true
	resp.Message = fmt.Sprintf("已验签并原子替换 (%s)，等待新版本上线", outStr)
	return resp
}

func (rt *agentRuntime) sendTransferProgress(prog protocol.TransferProgressMsg) {
	rt.mu.RLock()
	sess := rt.sess
	rt.mu.RUnlock()
	if sess == nil || sess.IsClosed() {
		return
	}
	_ = rt.sendOneShot(sess, protocol.MsgTransferProgress, prog)
}

func desiredConfigDigest(dcfg *protocol.DesiredConfigMsg) string {
	if dcfg.ConfigDigest != "" {
		return dcfg.ConfigDigest
	}
	if dcfg.Digest != "" {
		return dcfg.Digest
	}
	b, _ := json.Marshal(dcfg)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hashJSON(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// applyDesiredConfig 严格遵循：
// 1. 本地 policy.json 硬上限：min(本地上限, 期望配置)（A-06）；
// 2. 入站 Reconfigure 失败时记录 InboundError 且不覆盖 config.json，但照常启动全部监控/网络/拨测 worker（A-01）；
// 3. 仅当 Reconfigure 成功后才原子保存 config.json；
// 4. 仅重启配置指纹发生变化的 worker，未变化 worker 不被打断（A-02）。
func (rt *agentRuntime) applyDesiredConfig(parentCtx context.Context, dcfg *protocol.DesiredConfigMsg) protocol.ReportedConfigMsg {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if parentCtx.Err() != nil || (rt.ctrlGen != 0 && (rt.ctrlDone != parentCtx.Done() || rt.sess == nil || rt.sess.IsClosed())) {
		return protocol.ReportedConfigMsg{Error: "stale control session"}
	}

	rt.reloadPolicyIfChangedLocked(false)

	if dcfg.Version < rt.appliedCfgV && rt.appliedDigest != "" {
		return rt.buildReportedConfigMsgLocked(true, "")
	}

	effModules := lifecycle.ClampModules(dcfg.Modules, rt.policy)
	effInbound := lifecycle.ClampInbound(dcfg.Inbound, rt.policy)
	effDigest := desiredConfigDigest(dcfg)

	relayPub := rt.cfg.RelaySignPubB64
	if dcfg.RelaySignPubB64 != "" {
		relayPub = dcfg.RelaySignPubB64
	}

	// 热更新入站监听（未开 SSH 保持原 tls.Listen 一字不动；开 SSH 走 B2/B1；失败仅在旧监听获策略允许时保旧）
	inboundErrStr, sshErrStr, inboundReconfFailed := rt.reconcileInboundAndSSHLocked(
		effModules, dcfg.Inbound, effInbound, dcfg.DefaultSSHUser, relayPub, dcfg.RevokedInstIDs,
	)

	// 更新本地内存配置；仅在入站 Reconfigure 成功时把新 Inbound 原子落盘到 config.json
	rt.cfg.Modules = effModules
	if rt.policy != nil {
		rt.cfg.Profile = rt.policy.Profile
	} else {
		rt.cfg.Profile = dcfg.Profile
	}
	rt.cfg.RelaySignPubB64 = relayPub
	if strings.TrimSpace(dcfg.RelayPQPubB64) != "" {
		rt.cfg.RelayPQPubB64 = strings.TrimSpace(dcfg.RelayPQPubB64)
		if rt.inbound != nil {
			rt.inbound.SetRelayPQPubKey(rt.cfg.RelayPQPubB64)
		}
	}
	if strings.TrimSpace(dcfg.ReleasePQPubB64) != "" {
		rt.cfg.ReleasePQPubB64 = strings.TrimSpace(dcfg.ReleasePQPubB64)
	}
	if !inboundReconfFailed {
		rt.cfg.Inbound = effInbound
		if err := lifecycle.SaveLocalConfig(rt.dataDir, rt.cfg); err != nil {
			log.Printf("[agent] save local config failed: %v", err)
		}
	}

	effCfg := *dcfg
	effCfg.Modules = effModules
	effCfg.Inbound = effInbound
	rt.desiredCfg = &effCfg
	rt.appliedCfgV = dcfg.Version
	rt.appliedDigest = effDigest
	rt.inboundError = inboundErrStr
	rt.sshError = sshErrStr

	// 按子系统独立比对配置指纹，仅重启确实发生变更的 worker（修复 A-02）
	rt.reconcileWorkerLocked(parentCtx, &rt.metricsW, effModules.Metrics, hashJSON(struct {
		Interval int
		NICs     []string
	}{effCfg.MetricsIntervalSec, effCfg.IncludeNICs}), func(wCtx context.Context) {
		cfgCopy := effCfg
		rt.metricsWorker(wCtx, &cfgCopy)
	})

	for _, mod := range agentModules {
		if mod.reconcileLocked != nil {
			mod.reconcileLocked(rt, parentCtx, &effCfg)
		}
	}

	snap := rt.snapshotSSHStatusLocked()
	probeCounts := ""
	// hm:if network
	probeCounts = fmt.Sprintf("net=%d %s", len(effCfg.NetProbes), probeCounts)
	// hm:end
	log.Printf("[agent] applied config v%d digest=%.8s (profile=%s metrics=%v %s ops=%v relay=%v ssh_mode=%s inbound_err=%q ssh_err=%q)",
		dcfg.Version, effDigest, rt.cfg.Profile, effModules.Metrics, probeCounts, effModules.Ops, effInbound.RelayCapable, snap.ActualMode, inboundErrStr, sshErrStr)

	return rt.buildReportedConfigMsgLocked(true, "")
}

func (rt *agentRuntime) workersRunningLocked() bool {
	cfg := rt.desiredCfg
	if cfg == nil {
		return true
	}
	// hm:if network
	if hasLocalNetProbes(cfg) && !rt.netProbeW.running(rt.ctrlGen) {
		return false
	}
	// hm:end
	return !cfg.Modules.Metrics || rt.metricsW.running(rt.ctrlGen)
}

func (rt *agentRuntime) reconcileWorkerLocked(parentCtx context.Context, slot **workerHandle, enabled bool, cfgHash string, startFn func(context.Context)) {
	if !enabled {
		if *slot != nil {
			(*slot).cancel()
			*slot = nil
		}
		return
	}
	if (*slot).running(rt.ctrlGen) && (*slot).hash == cfgHash {
		return // 配置未变化，保持现有 worker 继续运行不打断
	}
	if *slot != nil {
		(*slot).cancel()
	}
	wCtx, wCancel := context.WithCancel(parentCtx)
	*slot = &workerHandle{hash: cfgHash, gen: rt.ctrlGen, ctx: wCtx, cancel: wCancel}
	started := make(chan struct{})
	go func() {
		defer wCancel() // worker 提前返回时不能再按哈希复用，下一次心跳会请求补推。
		close(started)
		if wCtx.Err() == nil {
			startFn(wCtx)
		}
	}()
	<-started
}

func (rt *agentRuntime) stopAllWorkers() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.stopAllWorkersLocked()
}

func (rt *agentRuntime) stopAllWorkersLocked() {
	rt.appliedDigest = ""
	if rt.metricsW != nil {
		rt.metricsW.cancel()
		rt.metricsW = nil
	}
	// hm:if network
	rt.stopNetProbesLocked()
	// hm:end
}

func (rt *agentRuntime) metricsWorker(ctx context.Context, dcfg *protocol.DesiredConfigMsg) {
	sec := dcfg.MetricsIntervalSec
	if sec < 2 {
		sec = 5
	}
	// 首次预热采样建立基线
	_, _ = rt.coll.Collect(dcfg.IncludeNICs)
	tk := time.NewTicker(time.Duration(sec) * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			if ctx.Err() != nil {
				return
			}
			sm, err := rt.coll.Collect(dcfg.IncludeNICs)
			if err != nil || ctx.Err() != nil {
				continue
			}
			rt.mu.Lock()
			rt.metricSeq++
			seq := rt.metricSeq
			sess := rt.sess
			rt.mu.Unlock()
			if ctx.Err() == nil {
				rt.sendIngestBatch(sess, protocol.MsgMetricBatch, seq, 1, &rt.ingest.Metrics, protocol.MetricBatchMsg{
					StreamID: rt.streamID, Seq: seq, Samples: []model.HostMetricSample{sm},
				})
			}
		}
	}
}

// sendHelloAndVerifyControlPQ 发送携带 Agent ML-DSA-87 频道绑定证明的 MsgHello，
// 并强制核验控制面返回的 ML-DSA-87 绑定证明与本地控制面公钥锚点，完成 CNSA 2.0 双向后量子身份认证。
func (rt *agentRuntime) sendHelloAndVerifyControlPQ(sess *yamux.Session, hello protocol.HelloMsg, tlsBinding []byte) error {
	st, err := sess.Open()
	if err != nil {
		return err
	}
	defer st.Close()
	_ = st.SetDeadline(time.Now().Add(15 * time.Second))
	if err := protocol.WriteJSONFrame(st, protocol.MsgHello, hello); err != nil {
		return err
	}
	typ, payload, err := protocol.ReadFrame(st)
	if err != nil {
		return fmt.Errorf("read CNSA 2.0 hello ack: %w", err)
	}
	if typ != protocol.MsgHelloAck {
		return fmt.Errorf("unexpected hello ack frame type %d", typ)
	}
	var ack protocol.HelloAckMsg
	if err := json.Unmarshal(payload, &ack); err != nil {
		return fmt.Errorf("decode hello ack: %w", err)
	}
	if !ack.OK {
		return fmt.Errorf("control rejected ML-DSA-87 channel binding: %s", ack.Error)
	}
	ctrlPub := strings.TrimSpace(ack.ControlPQPubB64)
	if ctrlPub == "" || strings.TrimSpace(ack.ControlPQBindingSigB64) == "" {
		return errors.New("control plane missing CNSA 2.0 ML-DSA-87 channel binding proof")
	}

	rt.mu.RLock()
	pinnedCtrlPub := ""
	if rt.cfg != nil {
		pinnedCtrlPub = strings.TrimSpace(rt.cfg.ControlPQPubB64)
	}
	rt.mu.RUnlock()
	if pinnedCtrlPub != "" && pinnedCtrlPub != ctrlPub {
		return errors.New("control plane ML-DSA-87 public key pin mismatch")
	}

	ctrlPayload := pki.BuildChannelBindingPayload("control", hello.HostID, hello.InstallationID, tlsBinding)
	if !pki.VerifyMLDSA87Base64(ctrlPub, pki.MLDSA87CtxChannelBinding, ctrlPayload, ack.ControlPQBindingSigB64) {
		return errors.New("control plane CNSA 2.0 ML-DSA-87 channel binding signature verification failed")
	}

	// 验证通过后锚定并持久化控制面全部 ML-DSA-87 公钥
	rt.mu.Lock()
	changed := false
	if rt.cfg != nil {
		if rt.cfg.ControlPQPubB64 == "" {
			rt.cfg.ControlPQPubB64 = ctrlPub
			changed = true
		}
		if rpq := strings.TrimSpace(ack.RelayPQPubB64); rpq != "" && rt.cfg.RelayPQPubB64 != rpq {
			rt.cfg.RelayPQPubB64 = rpq
			changed = true
		}
		if relpq := strings.TrimSpace(ack.ReleasePQPubB64); relpq != "" && rt.cfg.ReleasePQPubB64 != relpq {
			rt.cfg.ReleasePQPubB64 = relpq
			changed = true
		}
		if rt.inbound != nil && rt.cfg.RelayPQPubB64 != "" {
			rt.inbound.SetRelayPQPubKey(rt.cfg.RelayPQPubB64)
		}
		if changed && rt.dataDir != "" {
			if serr := lifecycle.SaveLocalConfig(rt.dataDir, rt.cfg); serr != nil {
				log.Printf("[agent] persist CNSA 2.0 ML-DSA-87 anchors failed: %v", serr)
			}
		}
	}
	rt.mu.Unlock()
	return nil
}

func (rt *agentRuntime) sendOneShot(sess *yamux.Session, typ protocol.MsgType, v any) error {
	st, err := sess.Open()
	if err != nil {
		return err
	}
	defer st.Close()
	_ = st.SetDeadline(time.Now().Add(10 * time.Second))
	return protocol.WriteJSONFrame(st, typ, v)
}

func (rt *agentRuntime) sendIngestBatch(sess *yamux.Session, typ protocol.MsgType, seq uint64, rows int, counters *model.SendCounters, msg any) {
	err := rt.sendBatchWithAck(sess, typ, seq, msg)
	rt.mu.Lock()
	counters.ProducedRows += uint64(rows)
	if err != nil {
		counters.FailedBatches++
		counters.UnconfirmedRows += uint64(rows)
	} else {
		counters.AckedRows += uint64(rows)
	}
	failed := counters.FailedBatches
	rt.mu.Unlock()
	if err != nil && (failed == 1 || failed%100 == 0) {
		log.Printf("[ingest] type=%d seq=%d rows=%d failed_batches=%d error=%v", typ, seq, rows, failed, err)
	}
}

func (rt *agentRuntime) sendBatchWithAck(sess *yamux.Session, typ protocol.MsgType, seq uint64, v any) error {
	if sess == nil {
		return errors.New("no control session")
	}
	st, err := sess.Open()
	if err != nil {
		return err
	}
	defer st.Close()
	_ = st.SetDeadline(time.Now().Add(15 * time.Second))
	if err := protocol.WriteJSONFrame(st, typ, v); err != nil {
		return err
	}
	kind, data, err := protocol.ReadFrame(st)
	if err != nil {
		return err
	}
	var ack protocol.BatchAck
	if kind != protocol.MsgBatchAck || json.Unmarshal(data, &ack) != nil || ack.StreamID != rt.streamID || ack.Seq != seq {
		return errors.New("batch acknowledgement mismatch")
	}
	return nil
}

func (rt *agentRuntime) getAppliedV() int64 {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.appliedCfgV
}

func (rt *agentRuntime) getAppliedState() (int64, string) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if !rt.workersRunningLocked() {
		return rt.appliedCfgV, ""
	}
	return rt.appliedCfgV, rt.appliedDigest
}

func randomDurationUpTo(maxDur time.Duration) time.Duration {
	if maxDur <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return maxDur / 2
	}
	v := binary.BigEndian.Uint64(b[:])
	return time.Duration(v % uint64(maxDur))
}

func jitterDuration(base time.Duration, ratio float64) time.Duration {
	if base <= 0 || ratio <= 0 {
		return base
	}
	span := time.Duration(float64(base) * ratio * 2)
	if span <= 0 {
		return base
	}
	offset := randomDurationUpTo(span) - span/2
	out := base + offset
	if out < 100*time.Millisecond {
		return 100 * time.Millisecond
	}
	return out
}
