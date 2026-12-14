package lifecycle

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

// PolicyAllowsSSH 严格按照安全公理「SSH 能力 ⊆ 本机 Ops 能力」校验是否允许开启直连 SSH。
// monitor-only、MaxModules.Ops=false、AllowInbound=false、legacy 推导策略或显式空用户禁名单一律绝对拒绝。
func PolicyAllowsSSH(policy *LocalPolicy, effModules model.ModulesConfig) (bool, string) {
	if policy == nil {
		return false, "本机策略未加载，拒绝开启直连 SSH"
	}
	if policy.Profile == model.ProfileMonitorOnly || !policy.MaxModules.Ops || !effModules.Ops {
		return false, "本机策略为 monitor-only 或未开启 Ops 能力，绝对禁止开启直连 SSH"
	}
	if !policy.AllowInbound {
		return false, "本机策略 (policy.json) 禁止开放入站（allow_inbound=false），请先执行本机策略迁移 hostmoon-agent policy enable-inbound"
	}
	if policy.Source == model.PolicySourceLegacy {
		return false, "本机缺少真实落盘的 policy.json（策略仅由旧配置推导），请执行 hostmoon-agent policy enable-inbound 固化策略"
	}
	if policy.SSHAllowedUsers != nil && len(*policy.SSHAllowedUsers) == 0 {
		return false, "本机策略 ssh_allowed_users 显式为空名单，禁止 SSH 登录"
	}
	return true, ""
}

// ResolveEffectiveSSHUsers 计算最终生效的 SSH 允许登录用户集合：
// 1. 期望名单非空则过滤合法用户名，空则回落 defaultUser（为空默认 "root"）；
// 2. 若本机策略 ssh_allowed_users 为 nil（未配置），直接采用期望名单（留空即回落 ["root"]）；
// 3. 若本机策略 ssh_allowed_users 为显式空切片 []，返回 nil 拒绝全部；
// 4. 若本机策略 ssh_allowed_users 为非空名单，与期望名单取交集。
func ResolveEffectiveSSHUsers(policy *LocalPolicy, desiredUsers []string, defaultUser string) []string {
	if policy != nil && policy.SSHAllowedUsers != nil && len(*policy.SSHAllowedUsers) == 0 {
		return nil
	}

	var desired []string
	seen := make(map[string]struct{})
	for _, raw := range desiredUsers {
		u := strings.TrimSpace(raw)
		if u == "" || !model.ValidSSHUsername(u) {
			continue
		}
		if _, ok := seen[u]; ok {
			continue
		}
		seen[u] = struct{}{}
		desired = append(desired, u)
	}
	if len(desired) == 0 {
		fb := strings.TrimSpace(defaultUser)
		if fb == "" || !model.ValidSSHUsername(fb) {
			fb = model.DefaultSSHTargetUser
		}
		desired = []string{fb}
	}

	if policy == nil || policy.SSHAllowedUsers == nil {
		return desired
	}

	localSet := make(map[string]struct{}, len(*policy.SSHAllowedUsers))
	for _, raw := range *policy.SSHAllowedUsers {
		u := strings.TrimSpace(raw)
		if u != "" && model.ValidSSHUsername(u) {
			localSet[u] = struct{}{}
		}
	}
	var out []string
	for _, u := range desired {
		if _, ok := localSet[u]; ok {
			out = append(out, u)
		}
	}
	return out
}

// ResolveEffectiveSSHMaxLeaseSec 取期望值、本机策略上限与全局安全区间的最严格值。
func ResolveEffectiveSSHMaxLeaseSec(policy *LocalPolicy, desiredSec int) int {
	eff := model.ClampSSHLeaseSec(desiredSec)
	if policy != nil && policy.SSHMaxLeaseSec > 0 {
		capSec := model.ClampSSHLeaseSec(policy.SSHMaxLeaseSec)
		if eff > capSec {
			eff = capSec
		}
	}
	return eff
}

// NormalizeListenAddr 校验并规范化监听地址（如 "0.0.0.0:18445"、"[::]:18445"、":18445"、"192.0.2.10:18445"）。
func NormalizeListenAddr(raw string) (string, int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, errors.New("listen address is empty")
	}
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, fmt.Errorf("invalid listen address %q: %w", raw, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("invalid listen port %q (must be 1..65535)", portStr)
	}
	host = strings.TrimSpace(host)
	if host != "" {
		ip := net.ParseIP(host)
		if ip == nil {
			return "", 0, fmt.Errorf("listen host %q must be an IP address or empty", host)
		}
		host = ip.String()
	}
	if host == "" {
		return fmt.Sprintf(":%d", port), port, nil
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), port, nil
}

// IsListenAddrAllowed 检查目标监听地址是否满足 policy.json 的 AllowInbound 与 AllowedListenAddrs 范围限制。
func IsListenAddrAllowed(policy *LocalPolicy, listenAddr string) bool {
	if policy == nil || !policy.AllowInbound {
		return false
	}
	if len(policy.AllowedListenAddrs) == 0 {
		return true
	}
	reqHost, reqPort, err := parseHostPortLoose(listenAddr)
	if err != nil || reqPort == "" {
		return false
	}
	reqIP := net.ParseIP(reqHost)

	for _, allowed := range policy.AllowedListenAddrs {
		ah, ap, aerr := parseHostPortLoose(allowed)
		if aerr != nil {
			continue
		}
		if ap != "" && ap != "*" && ap != reqPort {
			continue
		}
		// 策略允许通配绑定时，具体网卡 IP 或同端口通配均被允许
		if ah == "" || ah == "*" || ah == "0.0.0.0" || ah == "::" {
			return true
		}
		// 策略指定了具体网卡 IP 时，禁止放宽到通配地址
		if reqHost == "" || reqHost == "0.0.0.0" || reqHost == "::" {
			continue
		}
		if aIP := net.ParseIP(ah); aIP != nil && reqIP != nil && aIP.Equal(reqIP) {
			return true
		}
		if strings.EqualFold(ah, reqHost) {
			return true
		}
	}
	return false
}

func parseHostPortLoose(addr string) (host, port string, err error) {
	s := strings.TrimSpace(addr)
	if s == "" {
		return "", "", errors.New("empty addr")
	}
	if strings.Contains(s, ":") {
		h, p, err := net.SplitHostPort(s)
		if err == nil {
			return strings.TrimSpace(h), strings.TrimSpace(p), nil
		}
		// 裸 IPv6（无端口）视为仅限定 IP、不限端口
		if ip := net.ParseIP(strings.Trim(s, "[]")); ip != nil {
			return ip.String(), "*", nil
		}
		return "", "", err
	}
	if ip := net.ParseIP(s); ip != nil {
		return ip.String(), "*", nil
	}
	return "", "", fmt.Errorf("invalid addr %q", s)
}

// EnableInboundPolicy 实现无损本机策略迁移（hostmoon-agent policy enable-inbound [--listen <addr:port>]）：
// 仅原子更新 policy.json 的 AllowInbound=true 与允许监听范围，完整保留 host_id、installation_id、mTLS 证书与历史，
// 绝不走 bootstrap 重装，且对 monitor-only 或 MaxModules.Ops=false 节点绝对拒绝。
func EnableInboundPolicy(dataDir string, listenAddr string) (*LocalPolicy, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "/etc/hostmoon-agent"
	}
	cfgPath := filepath.Join(dataDir, "config.json")
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("read existing agent config (%s): %w", cfgPath, err)
	}
	var cfg LocalConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		return nil, fmt.Errorf("parse existing config.json: %w", err)
	}
	if strings.TrimSpace(cfg.HostID) == "" || strings.TrimSpace(cfg.InstallationID) == "" {
		return nil, errors.New("existing config.json missing host_id or installation_id")
	}

	policy, err := LoadLocalPolicy(dataDir, &cfg)
	if err != nil {
		return nil, fmt.Errorf("load local policy: %w", err)
	}
	if policy.Profile == model.ProfileMonitorOnly || !policy.MaxModules.Ops {
		return nil, errors.New("refused: monitor-only or ops-disabled node cannot enable inbound policy")
	}

	var normListen string
	if strings.TrimSpace(listenAddr) != "" {
		normListen, _, err = NormalizeListenAddr(listenAddr)
		if err != nil {
			return nil, err
		}
	}

	policy.AllowInbound = true
	policy.Source = model.PolicySourceFile
	if normListen != "" {
		if !slices.Contains(policy.AllowedListenAddrs, normListen) {
			policy.AllowedListenAddrs = append(policy.AllowedListenAddrs, normListen)
		}
	}
	now := time.Now().UTC()
	policy.UpdatedAt = &now
	if policy.CreatedAt.IsZero() {
		policy.CreatedAt = now
	}

	if err := SaveLocalPolicy(dataDir, policy); err != nil {
		return nil, fmt.Errorf("save policy.json atomically: %w", err)
	}
	return policy, nil
}
