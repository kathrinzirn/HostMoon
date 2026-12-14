package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"hostmoon/internal/server/agentgw"
	"hostmoon/internal/server/alerting"
	"hostmoon/internal/server/api"
	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/scheduler"
	"hostmoon/internal/server/storage"
	"hostmoon/internal/server/webembed"
	"hostmoon/modules"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
)

// Version 由构建脚本通过 -ldflags "-X main.Version=..." 注入。
var Version = modules.Version

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "modules" || os.Args[1] == "--modules") {
		fmt.Println(modules.Server())
		return
	}
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println(Version)
		return
	}

	// 本机紧急访问策略回滚子命令：hostmoon-server access rollback --data-dir /var/lib/hostmoon
	if len(os.Args) >= 3 && os.Args[1] == "access" && os.Args[2] == "rollback" {
		fs := flag.NewFlagSet("access-rollback", flag.ExitOnError)
		dataDir := fs.String("data-dir", envOr("HOSTMOON_DATA_DIR", "./data"), "data dir")
		_ = fs.Parse(os.Args[3:])
		meta, err := storage.OpenMetaStore(*dataDir)
		if err != nil {
			log.Fatalf("open meta: %v", err)
		}
		defer meta.Close()
		policy, err := meta.RollbackAccessPolicy()
		if err != nil {
			log.Fatalf("restore policy: %v", err)
		}
		current, err := meta.GetAccessPolicyImmutable()
		if err != nil || !current.Policy.UpdatedAt.Equal(policy.UpdatedAt) {
			log.Fatal("access policy changed again or could not be read back, verify the current policy")
		}
		fmt.Printf("Restored access policy on disk (mode=%s). Verify access with a new request. Older server versions require a restart.\n", policy.AdminMode)
		return
	}

	// 本机紧急恢复密码登录子命令（当全部 Passkey 丢失时在宿主机使用）：
	// hostmoon-server access reset-password --data-dir /var/lib/hostmoon
	if len(os.Args) >= 3 && os.Args[1] == "access" && os.Args[2] == "reset-password" {
		fs := flag.NewFlagSet("access-reset-password", flag.ExitOnError)
		dataDir := fs.String("data-dir", envOr("HOSTMOON_DATA_DIR", "./data"), "data dir")
		_ = fs.Parse(os.Args[3:])
		meta, err := storage.OpenMetaStore(*dataDir)
		if err != nil {
			log.Fatalf("open meta: %v", err)
		}
		defer meta.Close()
		if _, err := meta.ForceResetAdminPassword(*dataDir); err != nil {
			log.Fatalf("reset admin password failed: %v", err)
		}
		fmt.Printf("Admin password login re-enabled; new password written to %s (mode 0600).\n",
			filepath.Join(*dataDir, "bootstrap-admin.txt"))
		return
	}

	// 离线根 CA 续签中间 CA 子命令（R-5）：
	// hostmoon-server pki renew-intermediate --data-dir /var/lib/hostmoon --root-key /mnt/offline/root-ca.key
	if len(os.Args) >= 3 && os.Args[1] == "pki" && os.Args[2] == "renew-intermediate" {
		fs := flag.NewFlagSet("pki-renew-intermediate", flag.ExitOnError)
		dataDir := fs.String("data-dir", envOr("HOSTMOON_DATA_DIR", "./data"), "data dir")
		rootKey := fs.String("root-key", "", "path to offline root-ca.key")
		_ = fs.Parse(os.Args[3:])
		pkiDir := filepath.Join(*dataDir, "pki")
		if err := pki.RenewIntermediateWithRootKey(pkiDir, *rootKey); err != nil {
			log.Fatalf("renew intermediate CA failed: %v", err)
		}
		fmt.Printf("Renewed intermediate CA certificate in %s (5-year validity); restart hostmoon-server to serve the updated chain.\n", pkiDir)
		return
	}

	dataDir := flag.String("data-dir", envOr("HOSTMOON_DATA_DIR", "./data"), "persistent data directory")
	binDir := flag.String("bin-dir", envOr("HOSTMOON_BIN_DIR", "./dist"), "cross-compiled agent binary directory")
	agentListen := flag.String("agent-listen", envOr("HOSTMOON_AGENT_LISTEN", "0.0.0.0:18444"), "mTLS agent gateway listen addr")
	adminListen := flag.String("admin-listen", envOr("HOSTMOON_ADMIN_LISTEN", "127.0.0.1:18930"), "admin console & REST listen addr")
	publicListen := flag.String("public-listen", envOr("HOSTMOON_PUBLIC_LISTEN", "127.0.0.1:18932"), "public readonly status portal listen addr")
	controlPublicURL := flag.String("control-url", envOr("HOSTMOON_CONTROL_URL", "http://127.0.0.1:18930"), "public URL for bootstrap install.sh download")
	agentPublicAddr := flag.String("agent-addr", envOr("HOSTMOON_AGENT_ADDR", "127.0.0.1:18444"), "reachable host:port for agents to connect")
	serverSANs := flag.String("server-sans", envOr("HOSTMOON_SERVER_SANS", "127.0.0.1,localhost"), "comma-separated SANs for self-signed server cert")
	maxShards := flag.Int("max-open-shards", 0, "maximum cached SQLite shard handles (0 uses default 1024)")
	rawKeepDays := flag.Int("raw-keep-days", model.DefaultMetricsKeepDays, "fallback days to retain raw daily metric shards when storage_retention setting is unset")
	historyKeepDays := flag.Int("history-keep-days", 90, "days to retain meta database history records")
	verifyAgents := flag.Bool("verify-agents", strings.EqualFold(os.Getenv("HOSTMOON_VERIFY_AGENTS"), "true"), "verify all Agent packages before serving")
	geoIPList := flag.String("geoip-providers", envOr("HOSTMOON_GEOIP_PROVIDERS", "off"), "opt-in GeoIP provider order: ip.sb,ipwho.is,ipinfo.io or off")
	mods := serverModules()
	flag.Parse()
	geoIPProviders, err := domain.ParseGeoIPProviders(*geoIPList)
	if err != nil {
		log.Fatal(err)
	}
	if flag.NArg() != 0 {
		log.Fatal("unsupported server command, see --help")
	}

	config := domain.Config{
		DataDir: *dataDir, GeoIPProviders: geoIPProviders, BinDistDir: *binDir,
		ControlPublicURL: *controlPublicURL, AgentPublicAddr: *agentPublicAddr, Version: Version,
	}
	for _, mod := range mods {
		if mod.configure != nil {
			if err := mod.configure(&config); err != nil {
				log.Fatal(err)
			}
		}
	}
	if err := webembed.Validate(); err != nil {
		log.Fatal(err)
	}
	if *verifyAgents {
		if err := verifyAgentPackages(*binDir); err != nil {
			log.Fatalf("Agent packages unavailable (check --bin-dir): %v", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 1. 打开元库与按主机日分片时序存储
	meta, err := storage.OpenMetaStore(*dataDir)
	if err != nil {
		log.Fatalf("open meta store: %v", err)
	}
	defer meta.Close()

	generated, _, err := meta.EnsureAdminPassword(*dataDir, os.Getenv("HOSTMOON_ADMIN_PASSWORD"))
	if err != nil {
		log.Fatalf("init admin password: %v", err)
	}
	if generated {
		// P0-11：初始密码绝不写入 stdout/journald 日志，仅输出受限文件路径
		log.Printf("[auth] initial admin password generated and written to %s (mode 0600); change it after first login",
			filepath.Join(*dataDir, "bootstrap-admin.txt"))
	}

	if *maxShards < 0 {
		log.Fatal("--max-open-shards must be nonnegative")
	}
	metrics, err := storage.OpenMetricsStore(*dataDir, *rawKeepDays, *maxShards)
	if err != nil {
		log.Fatalf("open metrics store: %v", err)
	}
	defer metrics.Close()

	// 2. 初始化分级自签 PKI（离线根 CA + 在线中间 CA + 独立 RelayTicket / Release 密钥域）
	var sans []string
	for _, s := range strings.Split(*serverSANs, ",") {
		if t := pki.ParseHostSAN(s); t != "" {
			sans = append(sans, t)
		}
	}
	// O-31：支持 IPv6 字面量（如 [2001:db8::1]:18444）的准确 SAN 解析
	if hostPart := pki.ParseHostSAN(*agentPublicAddr); hostPart != "" {
		sans = append(sans, hostPart)
	}
	auth, err := pki.LoadOrInit(filepath.Join(*dataDir, "pki"), sans)
	if err != nil {
		log.Fatalf("init pki: %v", err)
	}
	log.Printf("[pki] Root CA Pin: sha256:%s (root_key_online=%v)", auth.RootPinSHA256(), auth.RootKeyOnline())

	// 3. 启动告警引擎（含持久化 Outbox Worker）、mTLS 网关与统一调度器
	alerts := alerting.NewEngine(meta, metrics)
	gw := agentgw.NewGateway(*agentListen, auth, meta, metrics, agentgw.EventCallbacks{})
	sched := scheduler.NewScheduler(meta, gw, auth, alerts)
	sched.SetMetricsStore(metrics)

	// 4. 初始化领域服务并一次性挂接网关回调，随后启动 mTLS 网关与调度器
	svc := domain.NewService(config, meta, metrics, auth, gw, sched, alerts)
	events := agentgw.EventCallbacks{
		OnHostMetrics:      alerts.EvaluateHostMetrics,
		OnTransferProgress: alerts.BroadcastTransferProgress,
		OnHostOnline: func(hostID string) {
			sched.ReconcileHostRuns(hostID)
			for _, mod := range mods {
				if mod.online != nil {
					mod.online(svc, hostID)
				}
			}
			svc.TriggerAutoEnrichHostGeoVendor(hostID, gw.RemoteIP(hostID))
		},
	}
	for _, mod := range mods {
		if mod.gateway != nil {
			mod.gateway(svc, &events)
		}
	}
	gw.SetCallbacks(events)
	if err := gw.Start(ctx); err != nil {
		log.Fatalf("start agent gateway: %v", err)
	}
	defer gw.Close()
	for _, mod := range mods {
		if mod.recover != nil {
			mod.recover(meta)
		}
	}

	go alerts.StartOutboxWorker(ctx)
	go alerts.StartOfflineWatcher(ctx, gw.IsOnline)
	sched.Start(ctx)

	go func() {
		tk := time.NewTicker(24 * time.Hour)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				if err := maintainHistory(mods, meta, *historyKeepDays); err != nil {
					log.Printf("[storage] history maintenance: %v", err)
				}
			}
		}
	}()

	// 后台按全局默认及逐节点覆写策略清理过期节点监控（默认 180 天）与网络数据（默认 365 天）分片（O-10 / O-19 / O-21）
	go func() {
		tk := time.NewTicker(6 * time.Hour)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				cfg, rerr := svc.GetStorageRetentionChecked()
				if rerr != nil {
					log.Printf("[storage] skip scheduled retention cleanup due to policy read error: %v", rerr)
					continue
				}
				b, c := metrics.EnforceRetentionWithPolicy(cfg)
				if c > 0 {
					log.Printf("[storage] retention reclaimed %d bytes (%d shard files, default_metrics=%dd default_network=%dd overrides=%d)",
						b, c, cfg.DefaultMetricsKeepDays, cfg.DefaultNetworkKeepDays, len(cfg.HostOverrides))
				}
			}
		}
	}()

	for _, mod := range mods {
		if mod.start != nil {
			mod.start(ctx, svc)
		}
	}
	go svc.StartPublicProjectionRefresher(ctx)

	srvs := api.NewServers(svc)

	startHTTP := func(name, addr string, h http.Handler) *http.Server {
		srv := &http.Server{
			Addr:              addr,
			Handler:           h,
			ReadHeaderTimeout: 15 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		go func() {
			log.Printf("[http] %s listening on http://%s", name, addr)
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Fatalf("[http] %s failed: %v", name, err)
			}
		}()
		return srv
	}

	listeners := []*http.Server{
		startHTTP("admin-console", *adminListen, srvs.AdminHandler()),
		startHTTP("public-status", *publicListen, srvs.PublicHandler()),
	}
	for _, mod := range mods {
		if mod.listener != nil {
			ep := mod.listener(srvs)
			listeners = append(listeners, startHTTP(ep.name, ep.addr, ep.handler))
		}
	}

	<-ctx.Done()
	log.Println("[hostmoon] shutting down gracefully...")
	shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, srv := range listeners {
		_ = srv.Shutdown(shCtx)
	}
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}
