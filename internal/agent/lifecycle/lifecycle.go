package lifecycle

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

// Version 为默认 Agent 版本号（可由主包 -X main.Version=... 覆盖注入）。
var Version = "1.0.0"

// LocalConfig 持久化在目标主机的 /etc/hostmoon-agent/config.json（权限 0600）。
type LocalConfig struct {
	ControlAddr     string              `json:"control_addr"`
	HostID          string              `json:"host_id"`
	InstallationID  string              `json:"installation_id"`
	RelaySignPubB64 string              `json:"relay_sign_pub_b64"`
	ReleaseSignPub  string              `json:"release_sign_pub_b64"`
	ControlPQPubB64 string              `json:"control_pq_pub_b64,omitempty"` // CNSA 2.0 控制面 ML-DSA-87 公钥锚点
	RelayPQPubB64   string              `json:"relay_pq_pub_b64,omitempty"`   // CNSA 2.0 中继票据 ML-DSA-87 公钥
	ReleasePQPubB64 string              `json:"release_pq_pub_b64,omitempty"` // CNSA 2.0 发行包 ML-DSA-87 公钥
	Profile         model.AgentProfile  `json:"profile"`
	Modules         model.ModulesConfig `json:"modules"`
	Inbound         model.InboundConfig `json:"inbound"`
}

// LocalPolicy 固化在只读文件 policy.json（权限 0400）中的本地能力硬上限（边界 1, A-06）。
// 任何来自控制面的期望配置均不得突破此本地硬上限；若需放宽，必须在本机执行策略子命令或重装。
type LocalPolicy struct {
	Profile            model.AgentProfile  `json:"profile"`
	MaxModules         model.ModulesConfig `json:"max_modules"`
	AllowInbound       bool                `json:"allow_inbound"`
	AllowedListenAddrs []string            `json:"allowed_listen_addrs,omitempty"`
	SSHAllowedUsers    *[]string           `json:"ssh_allowed_users,omitempty"` // nil=未显式限制(回落默认["root"]); &[]string{}=显式禁止全部; 非空=与下发取交集
	SSHMaxLeaseSec     int                 `json:"ssh_max_lease_sec,omitempty"` // 0=不高于全局上限900s
	CreatedAt          time.Time           `json:"created_at"`
	UpdatedAt          *time.Time          `json:"updated_at,omitempty"`
	Source             string              `json:"-"` // "file" | "legacy"（内存态标记，区分真实落盘与旧配置推导）
}

type InstallOpts struct {
	ControlAddr   string
	Token         string
	CAPin         string
	DataDir       string
	BinPath       string
	Profile       model.AgentProfile
	NoInbound     bool
	ListenPort    int
	AdvertiseAddr string
	NoService     bool // 容器或前台调试模式跳过 systemd/launchd 注册
	AgentVersion  string
}

// ComputePolicy 根据本地安装参数与服务端下发档位计算严格的本地能力上限（取最严格交集）。
func ComputePolicy(localProfile, remoteProfile model.AgentProfile, noInbound bool) *LocalPolicy {
	mods := model.ModuleLimitsForProfile(model.ProfileFull)
	if isValidProfile(localProfile) {
		lm := model.ModuleLimitsForProfile(localProfile)
		mods = intersectModules(mods, lm)
	}
	if isValidProfile(remoteProfile) {
		rm := model.ModuleLimitsForProfile(remoteProfile)
		mods = intersectModules(mods, rm)
	}
	effProfile := deriveProfileFromModules(mods, localProfile, remoteProfile)
	return &LocalPolicy{
		Profile:      effProfile,
		MaxModules:   mods,
		AllowInbound: !noInbound,
		CreatedAt:    time.Now().UTC(),
		Source:       model.PolicySourceFile,
	}
}

// ClampModules 取 min(本地硬上限, 期望配置)，确保服务端无法远程打开 monitor-only 的命令执行或 ops-lite 的监控采集。
func ClampModules(desired model.ModulesConfig, policy *LocalPolicy) model.ModulesConfig {
	desired = desired.ForBuild()
	if policy == nil {
		return desired
	}
	return intersectModules(desired, policy.MaxModules)
}

// ClampInbound 按本地入站硬上限裁剪入站与直连 SSH 配置（--no-inbound / monitor-only / legacy 不可被远程打开 SSH）。
func ClampInbound(desired model.InboundConfig, policy *LocalPolicy) model.InboundConfig {
	if policy == nil {
		return desired
	}
	if !policy.AllowInbound {
		desired.Enabled = false
		desired.RelayCapable = false
		desired.SSHEnabled = false
	}
	if policy.Profile == model.ProfileMonitorOnly || !policy.MaxModules.Ops || policy.Source == model.PolicySourceLegacy {
		desired.SSHEnabled = false
	}
	if policy.SSHAllowedUsers != nil && len(*policy.SSHAllowedUsers) == 0 {
		desired.SSHEnabled = false
	}
	if desired.SSHEnabled && policy.SSHMaxLeaseSec > 0 {
		eff := model.ClampSSHLeaseSec(desired.SSHMaxLeaseSec)
		capSec := model.ClampSSHLeaseSec(policy.SSHMaxLeaseSec)
		if eff > capSec {
			desired.SSHMaxLeaseSec = capSec
		}
	}
	return desired
}

func isValidProfile(p model.AgentProfile) bool {
	return p == model.ProfileFull || p == model.ProfileOpsLite || p == model.ProfileMonitorOnly
}

func intersectModules(a, b model.ModulesConfig) model.ModulesConfig {
	return model.ModulesConfig{
		Metrics:  a.Metrics && b.Metrics,
		NetProbe: a.NetProbe && b.NetProbe,
		SvcProbe: a.SvcProbe && b.SvcProbe,
		Ops:      a.Ops && b.Ops,
	}
}

func deriveProfileFromModules(m model.ModulesConfig, localProfile, remoteProfile model.AgentProfile) model.AgentProfile {
	if !m.Ops && (m.Metrics || m.NetProbe || m.SvcProbe) {
		return model.ProfileMonitorOnly
	}
	if m.Ops && !m.Metrics && !m.NetProbe && !m.SvcProbe {
		return model.ProfileOpsLite
	}
	if m == model.ModuleLimitsForProfile(model.ProfileFull) {
		return model.ProfileFull
	}
	if isValidProfile(localProfile) {
		return localProfile
	}
	if isValidProfile(remoteProfile) {
		return remoteProfile
	}
	return model.ProfileMonitorOnly
}

// WriteFileAtomic 通过 同目录临时文件 -> fsync -> chmod -> rename 实现防损坏原子落盘。
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hm-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return err
	}
	if err := SyncDir(dir); err != nil {
		return err
	}
	return nil
}

// SyncDir 对目录执行 fsync，确保 os.Rename 产生的目录项在掉电/崩溃后持久可见。
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		// 极少数虚拟文件系统（如部分只读/内存挂载）不支持目录 fsync，返回 EINVAL/EROFS 时安全忽略
		if errors.Is(syncErr, syscall.EINVAL) || errors.Is(syncErr, syscall.EROFS) {
			return closeErr
		}
		return syncErr
	}
	return closeErr
}

// EnrollAndInstall 完成：幂等待注册密钥落盘 -> CA-Pin 防 MITM 首次换证 -> 固化只读 policy.json(0400) 与 0600 配置/证书 -> 注册系统服务。
func EnrollAndInstall(opts InstallOpts) (*LocalConfig, error) {
	if opts.DataDir == "" {
		opts.DataDir = "/etc/hostmoon-agent"
	}
	if opts.AgentVersion == "" {
		opts.AgentVersion = Version
	}
	if opts.BinPath == "" {
		if exe, err := os.Executable(); err == nil {
			opts.BinPath = exe
		} else {
			opts.BinPath = "/usr/local/bin/hostmoon-agent"
		}
	}
	if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir data dir: %w", err)
	}

	// 1. 幂等加载或本地生成待注册私钥与 CSR（支持同公钥网络中断安全重试，私钥永不离开节点）
	privPEM, csrPEM, err := loadOrCreatePendingKeyAndCSR(opts.DataDir)
	if err != nil {
		return nil, err
	}

	var extraHosts []string
	if opts.AdvertiseAddr != "" {
		if h, _, err := net.SplitHostPort(opts.AdvertiseAddr); err == nil && h != "" {
			extraHosts = append(extraHosts, h)
		} else {
			extraHosts = append(extraHosts, opts.AdvertiseAddr)
		}
	}
	if hn, err := os.Hostname(); err == nil && hn != "" {
		extraHosts = append(extraHosts, hn)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			// A-28：排除 loopback 与 link-local，避免每张节点证书自动携带 127.0.0.1/::1
			if ipNet, ok := a.(*net.IPNet); ok && !ipNet.IP.IsLoopback() && !ipNet.IP.IsLinkLocalUnicast() && !ipNet.IP.IsLinkLocalMulticast() {
				extraHosts = append(extraHosts, ipNet.IP.String())
			}
		}
	}

	// 2. 通过 CA-Pin 锚定 TLS 连接控制面 mTLS 网关的 Bootstrap ALPN
	bootTLS := pki.BuildBootstrapClientTLSConfig(opts.CAPin, protocol.ALPNBootstrap)
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", opts.ControlAddr, bootTLS)
	if err != nil {
		return nil, fmt.Errorf("bootstrap connect %s failed: %w", opts.ControlAddr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

	if err := protocol.WriteJSONFrame(conn, protocol.MsgBootstrapReq, protocol.BootstrapReq{
		Token:        opts.Token,
		CSRPEM:       string(csrPEM),
		ExtraHosts:   extraHosts,
		AgentVersion: opts.AgentVersion,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
	}); err != nil {
		return nil, err
	}

	typ, payload, err := protocol.ReadFrame(conn)
	if err != nil || typ != protocol.MsgBootstrapResp {
		return nil, fmt.Errorf("invalid bootstrap response: %v", err)
	}
	var resp protocol.BootstrapResp
	if err := json.Unmarshal(payload, &resp); err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, errors.New("bootstrap rejected: " + resp.Error)
	}

	// 3. 计算并固化本地能力硬上限（policy.json 0400）
	policy := ComputePolicy(opts.Profile, resp.Profile, opts.NoInbound)

	// A-25：--advertise-addr 与 --listen-port 独立合并，不再强依赖同时提供
	inbound := resp.Inbound
	if opts.NoInbound {
		inbound.Enabled = false
		inbound.RelayCapable = false
	} else {
		if opts.ListenPort > 0 {
			inbound.Enabled = true
			inbound.ListenPort = opts.ListenPort
			inbound.ListenAddr = fmt.Sprintf(":%d", opts.ListenPort)
		}
		if opts.AdvertiseAddr != "" {
			if h, pStr, err := net.SplitHostPort(opts.AdvertiseAddr); err == nil {
				if h != "" {
					inbound.AdvertiseHost = h
				}
				if p, err := strconv.Atoi(pStr); err == nil && p > 0 {
					inbound.AdvertisePort = p
				}
			} else {
				inbound.AdvertiseHost = strings.TrimSpace(opts.AdvertiseAddr)
			}
		}
	}
	inbound = ClampInbound(inbound, policy)
	modules := ClampModules(resp.Modules, policy)

	cfg := &LocalConfig{
		ControlAddr:     opts.ControlAddr,
		HostID:          resp.HostID,
		InstallationID:  resp.InstallationID,
		RelaySignPubB64: resp.RelaySignPubB64,
		ReleaseSignPub:  resp.ReleaseSignPub,
		ControlPQPubB64: resp.ControlPQPubB64,
		RelayPQPubB64:   resp.RelayPQPubB64,
		ReleasePQPubB64: resp.ReleasePQPubB64,
		Profile:         policy.Profile,
		Modules:         modules,
		Inbound:         inbound,
	}

	// 4. 原子落盘私钥、证书、CA Bundle、只读能力策略（0400）与配置（0600）
	if err := WriteFileAtomic(filepath.Join(opts.DataDir, "agent.key"), privPEM, 0o600); err != nil {
		return nil, err
	}
	if err := WriteFileAtomic(filepath.Join(opts.DataDir, "agent.crt"), []byte(resp.CertChainPEM), 0o600); err != nil {
		return nil, err
	}
	if err := WriteFileAtomic(filepath.Join(opts.DataDir, "ca-bundle.crt"), []byte(resp.CABundlePEM), 0o644); err != nil {
		return nil, err
	}
	if err := SaveLocalPolicy(opts.DataDir, policy); err != nil {
		return nil, err
	}
	if err := SaveLocalConfig(opts.DataDir, cfg); err != nil {
		return nil, err
	}

	// 注册并落盘成功后清理待注册临时密钥文件
	_ = os.Remove(filepath.Join(opts.DataDir, "pending-agent.key"))
	_ = os.Remove(filepath.Join(opts.DataDir, "pending-agent.csr"))

	if !opts.NoService {
		if err := installSystemService(opts.BinPath, opts.DataDir); err != nil {
			fmt.Fprintf(os.Stderr, "[HostMoon] 提示: 注册系统服务跳过/未完成 (%v)，可直接使用 `hostmoon-agent run --data-dir %s` 启动\n", err, opts.DataDir)
		}
	}
	return cfg, nil
}

// loadOrCreatePendingKeyAndCSR 检查是否存在上次未完成注册遗留的密钥与 CSR；若存在且有效则复用以支持幂等重试。
func loadOrCreatePendingKeyAndCSR(dataDir string) (privPEM, csrPEM []byte, err error) {
	keyPath := filepath.Join(dataDir, "pending-agent.key")
	csrPath := filepath.Join(dataDir, "pending-agent.csr")

	if kb, kerr := os.ReadFile(keyPath); kerr == nil {
		if cb, cerr := os.ReadFile(csrPath); cerr == nil {
			if validateKeyAndCSRPair(kb, cb) {
				return kb, cb, nil
			}
		}
	}

	privPEM, csrPEM, _, err = pki.GenerateAgentKeyAndCSR("hostmoon-agent")
	if err != nil {
		return nil, nil, err
	}
	if err := WriteFileAtomic(keyPath, privPEM, 0o600); err != nil {
		return nil, nil, fmt.Errorf("persist pending key: %w", err)
	}
	if err := WriteFileAtomic(csrPath, csrPEM, 0o600); err != nil {
		return nil, nil, fmt.Errorf("persist pending csr: %w", err)
	}
	return privPEM, csrPEM, nil
}

func validateKeyAndCSRPair(keyPEM, csrPEM []byte) bool {
	kb, _ := pem.Decode(keyPEM)
	cb, _ := pem.Decode(csrPEM)
	if kb == nil || cb == nil {
		return false
	}
	priv, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return false
	}
	csr, err := x509.ParseCertificateRequest(cb.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		return false
	}
	return priv.PublicKey.Equal(csr.PublicKey)
}

// SaveLocalPolicy 将本地能力硬上限原子写入只读 policy.json（权限 0400）。
func SaveLocalPolicy(dataDir string, p *LocalPolicy) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(dataDir, "policy.json"), b, 0o400)
}

// LoadLocalPolicy 加载本地只读能力策略；若旧安装目录尚无 policy.json，则依据已有配置推导保守默认上限并标记 Source=legacy。
func LoadLocalPolicy(dataDir string, fallback *LocalConfig) (*LocalPolicy, error) {
	raw, err := os.ReadFile(filepath.Join(dataDir, "policy.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && fallback != nil {
			p := ComputePolicy(fallback.Profile, fallback.Profile, !fallback.Inbound.Enabled)
			p.Source = model.PolicySourceLegacy
			return p, nil
		}
		return nil, err
	}
	var p LocalPolicy
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse policy.json: %w", err)
	}
	p.Source = model.PolicySourceFile
	return &p, nil
}

// SaveLocalConfig 原子持久化本地配置（0600）。
func SaveLocalConfig(dataDir string, cfg *LocalConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(dataDir, "config.json"), b, 0o600)
}

func LoadLocalConfig(dataDir string) (*LocalConfig, *tls.Config, error) {
	raw, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil {
		return nil, nil, err
	}
	var cfg LocalConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, nil, err
	}
	tlsCfg, err := LoadTLSConfig(dataDir, cfg.ControlAddr)
	if err != nil {
		return nil, nil, err
	}
	return &cfg, tlsCfg, nil
}

// LoadTLSConfig 从本地数据目录重新读取 CA Bundle、节点证书与私钥并构建 mTLS 配置（用于证书自动续签后平滑切换）。
func LoadTLSConfig(dataDir, controlAddr string) (*tls.Config, error) {
	caPEM, err := os.ReadFile(filepath.Join(dataDir, "ca-bundle.crt"))
	if err != nil {
		return nil, err
	}
	certPEM, err := os.ReadFile(filepath.Join(dataDir, "agent.crt"))
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dataDir, "agent.key"))
	if err != nil {
		return nil, err
	}
	host, _, _ := net.SplitHostPort(controlAddr)
	if host == "" {
		host = pki.ParseHostSAN(controlAddr)
	}
	return pki.BuildAgentTLSConfig(caPEM, certPEM, keyPEM, []string{protocol.ALPNControl}, host)
}

// LoadAgentCertExpiry 读取当前本地 agent.crt 叶子证书的到期时间。
func LoadAgentCertExpiry(dataDir string) (time.Time, error) {
	certPEM, err := os.ReadFile(filepath.Join(dataDir, "agent.crt"))
	if err != nil {
		return time.Time{}, err
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return time.Time{}, errors.New("invalid agent.crt PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, err
	}
	return cert.NotAfter.UTC(), nil
}

// GenerateRenewalCSR 复用本地 agent.key 私钥生成续签 CSR（避免替换证书期间出现密钥/证书不匹配窗口）。
func GenerateRenewalCSR(dataDir, hostHint string) ([]byte, error) {
	keyPEM, err := os.ReadFile(filepath.Join(dataDir, "agent.key"))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("invalid agent.key PEM")
	}
	var priv *ecdsa.PrivateKey
	if k, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		priv = k
	} else if pk, err2 := x509.ParsePKCS8PrivateKey(block.Bytes); err2 == nil {
		ek, ok := pk.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("agent.key is not ECDSA")
		}
		priv = ek
	} else {
		return nil, fmt.Errorf("parse agent.key: %w", err)
	}
	if hostHint == "" {
		hostHint = "hostmoon-agent"
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: hostHint},
	}, priv)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}), nil
}

// SaveAgentCertAtomic 校验新证书链与本地私钥完全匹配后，执行 write temp -> fsync -> rename 原子替换 agent.crt。
func SaveAgentCertAtomic(dataDir string, certChainPEM []byte) error {
	keyPEM, err := os.ReadFile(filepath.Join(dataDir, "agent.key"))
	if err != nil {
		return fmt.Errorf("read local key: %w", err)
	}
	if _, err := tls.X509KeyPair(certChainPEM, keyPEM); err != nil {
		return fmt.Errorf("new certificate does not match local key: %w", err)
	}
	block, _ := pem.Decode(certChainPEM)
	if block == nil {
		return errors.New("invalid cert chain PEM")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return fmt.Errorf("parse leaf certificate: %w", err)
	}
	return WriteFileAtomic(filepath.Join(dataDir, "agent.crt"), certChainPEM, 0o600)
}

func installSystemService(binPath, dataDir string) error {
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("systemctl"); err != nil {
			return errors.New("systemctl not found")
		}
		if _, err := os.Stat("/run/systemd/system"); err != nil {
			return errors.New("systemd not running as PID 1")
		}
		unit := fmt.Sprintf(`[Unit]
Description=HostMoon Unified Monitoring & Ops Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s run --data-dir %s
Restart=always
RestartSec=3
LimitNOFILE=4096

[Install]
WantedBy=multi-user.target
`, binPath, dataDir)
		if err := WriteFileAtomic("/etc/systemd/system/hostmoon-agent.service", []byte(unit), 0o644); err != nil {
			return err
		}
		_ = exec.Command("systemctl", "daemon-reload").Run()
		if err := exec.Command("systemctl", "enable", "hostmoon-agent.service").Run(); err != nil {
			return err
		}
		return exec.Command("systemctl", "restart", "hostmoon-agent.service").Run()
	}

	if runtime.GOOS == "darwin" {
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>run</string>
    <string>--data-dir</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
</dict>
</plist>
`, launchdLabel, binPath, dataDir)
		plistPath := launchdPlistPath()
		if err := WriteFileAtomic(plistPath, []byte(plist), 0o644); err != nil {
			return err
		}
		_ = exec.Command("launchctl", "unload", plistPath).Run()
		return exec.Command("launchctl", "load", "-w", plistPath).Run()
	}
	return nil
}
