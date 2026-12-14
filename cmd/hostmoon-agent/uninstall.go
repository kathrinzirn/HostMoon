package main

import (
	"context"
	"crypto/tls"
	"flag"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa87"

	"hostmoon/internal/agent/lifecycle"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

type uninstallReporter struct {
	request protocol.SelfUninstallMsg
	install string
	addr    string
	tls     *tls.Config
	key     *mldsa87.PrivateKey
}

// report 在证书被吊销后仍能通过已有的服务端认证 bootstrap 入口送达。
// 身份由原会话绑定公钥验证。回执丢失只能影响结果核实，不得阻塞本机清理。
func (r uninstallReporter) report(stage string) {
	if r.request.RequestID == "" || r.key == nil || r.tls == nil {
		return
	}
	receipt := protocol.UninstallReceipt{
		RequestID: r.request.RequestID, InstallationID: r.install, Purge: r.request.Purge, Stage: stage,
	}
	sig, err := pki.SignMLDSA87Base64(r.key, protocol.UninstallProofContext, receipt.Payload())
	if err != nil {
		log.Printf("[agent] uninstall receipt signing failed: %v", err)
		return
	}
	receipt.Signature = sig
	cfg := pki.EnforcePostQuantumTLS(r.tls.Clone())
	cfg.Certificates = nil
	cfg.NextProtos = []string{protocol.ALPNBootstrap}
	cfg.VerifyConnection = verifyControlServerConnection
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	conn, err := (&tls.Dialer{Config: cfg}).DialContext(ctx, "tcp", r.addr)
	if err != nil {
		log.Printf("[agent] uninstall %s receipt unavailable: %v", stage, err)
		return
	}
	defer conn.Close()
	dl, _ := ctx.Deadline()
	_ = conn.SetDeadline(dl)
	if err := protocol.WriteJSONFrame(conn, protocol.MsgUninstallReceipt, receipt); err != nil {
		log.Printf("[agent] uninstall %s receipt failed: %v", stage, err)
	}
}

func (rt *agentRuntime) startUninstall(req protocol.SelfUninstallMsg) {
	rt.mu.RLock()
	reporter := uninstallReporter{req, rt.cfg.InstallationID, rt.cfg.ControlAddr, rt.tlsCfg, rt.pqPriv}
	rt.mu.RUnlock()
	if !rt.upgradeMu.TryLock() {
		reporter.report(protocol.UninstallFailed)
		return
	}
	defer rt.upgradeMu.Unlock()
	if reporter.install == "" || rt.restartPath != "" || rt.uninstalling {
		reporter.report(protocol.UninstallFailed)
		return
	}
	rt.uninstalling = true
	rt.setDraining(true)
	rt.stopAllWorkers()
	rt.stopModules(true)
	if err := lifecycle.LaunchUninstall(rt.dataDir, reporter.install, req); err != nil {
		log.Printf("[agent] failed to hand off uninstall: %v", err)
		reporter.report(protocol.UninstallFailed)
		rt.uninstalling = false
	}
}

func cmdUninstallJob(args []string) {
	fs := flag.NewFlagSet("_uninstall", flag.ContinueOnError)
	dir := fs.String("data-dir", "", "installed agent data directory")
	install := fs.String("installation-id", "", "expected agent installation")
	pid := fs.Int("service-pid", 0, "original managed service pid")
	purge := fs.Bool("purge", false, "remove configuration and binary")
	id := fs.String("request-id", "", "cleanup request")
	if fs.Parse(args) != nil || *dir == "" || *install == "" || *pid < 0 {
		return
	}
	defer lifecycle.FinishUninstallJob(*pid)
	reporter := uninstallReporter{
		request: protocol.SelfUninstallMsg{Purge: *purge, RequestID: *id}, install: *install,
	}
	if *id != "" {
		cfg, tlsCfg, err := lifecycle.LoadLocalConfig(*dir)
		if err == nil && cfg.InstallationID == *install {
			reporter.addr, reporter.tls = cfg.ControlAddr, tlsCfg
			path := filepath.Join(*dir, "agent-identity.mldsa87.seed")
			if _, err := os.Stat(path); err == nil {
				reporter.key, _, _ = pki.LoadOrInitMLDSA87(path)
			}
		}
	}
	reporter.report(protocol.UninstallAccepted)
	if err := lifecycle.UninstallInstallation(*dir, *purge, *install, *pid); err != nil {
		log.Printf("[agent] uninstall incomplete: %v", err)
		reporter.report(protocol.UninstallFailed)
		return
	}
	reporter.report(protocol.UninstallCompleted)
}
