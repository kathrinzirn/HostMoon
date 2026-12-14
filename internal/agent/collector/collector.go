package collector

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

// Collector 为不同操作系统提供统一的零 CGO 主机硬件采集接口。
type Collector interface {
	ProbeCapabilities(agentVersion string) model.HostCapabilities
	Collect(includeNICs []string) (model.HostMetricSample, error)
}

func probeCommonCapabilities(agentVersion string) model.HostCapabilities {
	hn, _ := os.Hostname()
	caps := model.HostCapabilities{
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		Hostname:     hn,
		CPUCores:     runtime.NumCPU(),
		AgentVersion: agentVersion,
		// hm:if webssh
		WebRTCSSH: runtime.GOOS == "linux" || runtime.GOOS == "darwin",
		// hm:end
	}
	// 探测 python3 版本（对齐 sit-ops 环境检查能力）
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "python3", "--version").CombinedOutput(); err == nil {
		caps.PythonVersion = strings.TrimSpace(string(out))
	}

	// hm:if network
	probeICMPCapabilities(&caps)
	// hm:end

	// 枚举网卡 IPv4 / IPv6、非回环网卡名及 Tailscale 地址
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagUp == 0 {
			continue
		}
		if strings.TrimSpace(ifc.Name) != "" {
			caps.NetIfaces = append(caps.NetIfaces, ifc.Name)
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP.IsLinkLocalUnicast() || ipNet.IP.IsLoopback() {
				continue
			}
			ipStr := ipNet.IP.String()
			if strings.Contains(strings.ToLower(ifc.Name), "tailscale") || strings.HasPrefix(ipStr, "100.") {
				caps.TailscaleIPs = append(caps.TailscaleIPs, ipStr)
			}
			if ipNet.IP.To4() != nil {
				caps.HasIPv4 = true
				caps.IPv4Addrs = append(caps.IPv4Addrs, ipStr)
			} else {
				caps.HasIPv6 = true
				caps.IPv6Addrs = append(caps.IPv6Addrs, ipStr)
			}
		}
	}
	return caps
}

func isPhysicalNIC(name string, allowList []string) bool {
	if len(allowList) > 0 {
		for _, a := range allowList {
			if strings.EqualFold(a, name) {
				return true
			}
		}
		return false
	}
	// 排除 VLAN 子接口（如 eth0.100）
	if strings.Contains(name, ".") {
		return false
	}
	low := strings.ToLower(name)
	for _, skip := range []string{
		"lo", "docker", "veth", "br-", "virbr", "vmbr", "vmnet", "vbox",
		"tun", "tap", "tailscale", "sing", "wg", "utun", "awdl", "llw", "bridge",
		"bond", "team", "ifb", "cni", "flannel", "kube", "zt", "ppp",
		"dummy", "sit", "gre", "ip6tnl", "gif", "stf", "anpi",
	} {
		if low == skip || strings.HasPrefix(low, skip) {
			return false
		}
	}
	return true
}

// sysNetHasAnyDevice 预检查 sysfs 网卡列表中是否存在任意具备 /device 节点的物理/半虚拟化网卡，
// 供批量过滤网卡时提到循环外计算一次，避免 O(K^2) 次重复 os.Lstat 系统调用。
func sysNetHasAnyDevice(sysNetDir string, allNames []string) bool {
	if sysNetDir == "" {
		return false
	}
	for _, other := range allNames {
		if _, err := os.Lstat(filepath.Join(sysNetDir, other, "device")); err == nil {
			return true
		}
	}
	return false
}

// Linux 以实际拓扑选择统计层。bond/team 有聚合口时只取聚合口，
// PVE 网桥仍取物理口，容器无 /device 时沿用名称过滤。
func linuxBillingNICs(sysNetDir string, allNames, allowList []string) (map[string]bool, bool) {
	selected := make(map[string]bool)
	present := make(map[string]bool, len(allNames))
	for _, name := range allNames {
		present[name] = true
	}
	partial := false
	for _, name := range allowList {
		if !present[name] {
			// 兼容旧配置的不区分大小写匹配，精确名称优先。
			for _, candidate := range allNames {
				if strings.EqualFold(name, candidate) {
					name = candidate
					break
				}
			}
		}
		if present[name] {
			selected[name] = true
		} else {
			partial = true
		}
	}
	hasDevice := len(allowList) == 0 && sysNetHasAnyDevice(sysNetDir, allNames)
	for _, name := range allNames {
		if len(allowList) > 0 && !selected[name] {
			continue
		}
		dir := filepath.Join(sysNetDir, name)
		link := filepath.Join(dir, "master")
		if target, err := os.Readlink(link); err == nil {
			master := filepath.Base(target)
			_, bondErr := os.Stat(filepath.Join(sysNetDir, master, "bonding"))
			if present[master] && (bondErr == nil || strings.HasPrefix(master, "bond") || strings.HasPrefix(master, "team")) &&
				(len(allowList) == 0 || selected[master]) {
				selected[master] = true
				delete(selected, name)
				continue
			}
		} else if len(allowList) == 0 && !os.IsNotExist(err) {
			// master 存在但拓扑不可读时，不能把从口再统计一次。
			continue
		}
		if len(allowList) != 0 || !isPhysicalNIC(name, nil) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, "device")); err == nil || !hasDevice {
			selected[name] = true
		}
	}
	return selected, partial || len(selected) == 0
}

func isLinuxPhysicalNIC(sysNetDir, name string, allowList []string, allNames []string) bool {
	selected, _ := linuxBillingNICs(sysNetDir, allNames, allowList)
	return selected[name]
}

// resolveBlockDevName 解析 /dev/mapper/* 等设备符号链接到 /proc/diskstats 中的真实块设备名（如 dm-0）。
func resolveBlockDevName(devPath string) string {
	devPath = strings.TrimSpace(devPath)
	if devPath == "" {
		return ""
	}
	if target, err := os.Readlink(devPath); err == nil && target != "" {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(devPath), target)
		}
		if resolved, err2 := filepath.EvalSymlinks(target); err2 == nil && resolved != "" {
			return filepath.Base(resolved)
		}
		return filepath.Base(target)
	}
	if resolved, err := filepath.EvalSymlinks(devPath); err == nil && resolved != "" {
		return filepath.Base(resolved)
	}
	return filepath.Base(devPath)
}

// unescapeProcMountPath 还原 /proc/mounts 中的八进制转义字符（如 \040 -> 空格，A-26）。
func unescapeProcMountPath(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	replacer := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	)
	return replacer.Replace(s)
}

// shouldSkipMountPoint 精确排除容器运行期临时挂载点，避免误排除包含 "pod" 的正常路径（如 /srv/podcasts，A-26）。
func shouldSkipMountPoint(mp string) bool {
	if strings.Contains(mp, "/docker/") ||
		strings.HasPrefix(mp, "/var/lib/docker") ||
		strings.Contains(mp, "/kubelet/pods/") ||
		strings.HasPrefix(mp, "/run/containerd") ||
		strings.HasPrefix(mp, "/snap/") {
		return true
	}
	return false
}

// parseDarwinNetstatIBN 解析 macOS `netstat -ibn` 输出，兼容带 MAC 地址（11 列）与无 MAC 地址（10 列）接口避免列错位。
func parseDarwinNetstatIBN(output string, includeNICs []string) map[string][2]uint64 {
	res := make(map[string][2]uint64)
	for _, line := range strings.Split(output, "\n") {
		f := strings.Fields(line)
		// 格式：Name Mtu Network [Address] Ipkts Ierrs Ibytes Opkts Oerrs Obytes Coll
		// 无论是否包含 Address 列，最后 7 列始终固定为 Ipkts..Coll，因此 Ibytes=len-5，Obytes=len-2。
		if len(f) < 10 || !strings.HasPrefix(f[2], "<Link#") {
			continue
		}
		name := strings.TrimSuffix(f[0], "*")
		if name == "" || !isPhysicalNIC(name, includeNICs) {
			continue
		}
		if _, exists := res[name]; exists {
			continue
		}
		rx, err1 := strconv.ParseUint(f[len(f)-5], 10, 64)
		tx, err2 := strconv.ParseUint(f[len(f)-2], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		res[name] = [2]uint64{rx, tx}
	}
	return res
}
