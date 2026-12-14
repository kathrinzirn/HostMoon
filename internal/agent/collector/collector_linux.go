//go:build linux

package collector

import (
	"bufio"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"hostmoon/pkg/model"
)

type linuxCollector struct {
	mu          sync.Mutex
	rootDevName string // 精准归属本容器/宿主的根磁盘设备名（防 LXC lxcfs 暴露 31 盘失真）
	bootID      string // /proc/sys/kernel/random/boot_id，用于断连期间同次启动计数器分摊
	lastTs      time.Time
	lastCPU     cpuTicks
	lastDisk    diskTicks
	lastNICs    map[string]nicBytes
	lastTCP     tcpCounters
	hasPrev     bool
}

type cpuTicks struct {
	user, nice, sys, idle, iowait, irq, softirq, steal uint64
}

type diskTicks struct {
	readSectors, writeSectors, ioMs uint64
}

type nicBytes struct {
	rx, tx uint64
}

type tcpCounters struct {
	retrans, inSegs, outSegs, listenDrops uint64
}

func New() Collector {
	c := &linuxCollector{
		lastNICs: make(map[string]nicBytes),
	}
	c.rootDevName = detectRootBlockDevice()
	c.bootID = readLinuxBootID()
	return c
}

func readLinuxBootID() string {
	if b, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}

func (c *linuxCollector) ProbeCapabilities(agentVersion string) model.HostCapabilities {
	caps := probeCommonCapabilities(agentVersion)
	caps.RootDiskDevice = c.rootDevName

	if c.bootID != "" {
		caps.BootID = c.bootID
	} else {
		caps.BootID = readLinuxBootID()
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		caps.Kernel = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				caps.Distro = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
				break
			}
		}
	}
	if b, err := os.ReadFile("/proc/1/environ"); err == nil && strings.Contains(string(b), "container=lxc") {
		caps.Virt = "lxc"
	} else if _, err := os.Stat("/.dockerenv"); err == nil {
		caps.Virt = "container"
	} else {
		caps.Virt = "linux"
	}
	mem := readMemInfo()
	caps.MemTotalBytes = mem["MemTotal"]
	if st, err := statFS("/"); err == nil {
		caps.DiskTotalBytes = st.TotalBytes
	}
	return caps
}

func (c *linuxCollector) Collect(includeNICs []string) (model.HostMetricSample, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.bootID == "" {
		c.bootID = readLinuxBootID()
	}

	now := time.Now().UTC()
	dt := now.Sub(c.lastTs).Seconds()
	s := model.HostMetricSample{
		TimestampMs:   now.UnixMilli(),
		BootID:        c.bootID,
		DiskIOUtilPct: -1,
	}

	// 1. CPU 分态
	curCPU := readCPUTicks()
	if c.hasPrev && dt > 0 {
		du := float64(subSafe(curCPU.user, c.lastCPU.user) + subSafe(curCPU.nice, c.lastCPU.nice))
		ds := float64(subSafe(curCPU.sys, c.lastCPU.sys))
		di := float64(subSafe(curCPU.idle, c.lastCPU.idle))
		dw := float64(subSafe(curCPU.iowait, c.lastCPU.iowait))
		dq := float64(subSafe(curCPU.irq, c.lastCPU.irq) + subSafe(curCPU.softirq, c.lastCPU.softirq))
		do := float64(subSafe(curCPU.steal, c.lastCPU.steal))
		tot := du + ds + di + dw + dq + do
		if tot > 0 {
			s.CPUUserPct = du * 100 / tot
			s.CPUSysPct = ds * 100 / tot
			s.CPUIdlePct = di * 100 / tot
			s.CPUIOWaitPct = dw * 100 / tot
			s.CPUIRQPct = dq * 100 / tot
			s.CPUOtherPct = do * 100 / tot
			s.CPUUsedPct = 100 - s.CPUIdlePct
			if s.CPUUsedPct < 0 {
				s.CPUUsedPct = 0
			}
		}
	}

	// 2. Load & Uptime
	s.Load1, s.Load5, s.Load15 = readLoadAvg()
	s.UptimeSec = readUptimeSec()

	// 3. 内存与 Swap
	mem := readMemInfo()
	s.MemTotalBytes = mem["MemTotal"]
	s.MemFreeBytes = mem["MemFree"]
	s.MemCacheBytes = mem["Cached"] + mem["Buffers"] + mem["SReclaimable"]
	s.MemAvailBytes = mem["MemAvailable"]
	if s.MemAvailBytes == 0 && s.MemTotalBytes > 0 {
		s.MemAvailBytes = s.MemFreeBytes + s.MemCacheBytes
	}
	if s.MemTotalBytes > s.MemAvailBytes {
		s.MemUsedBytes = s.MemTotalBytes - s.MemAvailBytes
	}
	if s.MemTotalBytes > 0 {
		s.MemUsedPct = float64(s.MemUsedBytes) * 100.0 / float64(s.MemTotalBytes)
	}
	s.SwapTotal = mem["SwapTotal"]
	if s.SwapTotal > mem["SwapFree"] {
		s.SwapUsed = s.SwapTotal - mem["SwapFree"]
	}

	// 4. 分区与归属根盘 DiskIO（彻底避开 LXC lxcfs 31 盘聚合失真）
	s.Partitions = readPartitions()
	if rootP, err := statFS("/"); err == nil {
		s.DiskTotalBytes = rootP.TotalBytes
		s.DiskAvailBytes = rootP.AvailBytes
		s.DiskUsedBytes = rootP.UsedBytes
	}
	curDisk, hasDisk := readDiskTicks(c.rootDevName)
	if hasDisk && c.hasPrev && dt > 0 {
		s.DiskReadBps = float64(subSafe(curDisk.readSectors, c.lastDisk.readSectors)*512) / dt
		s.DiskWriteBps = float64(subSafe(curDisk.writeSectors, c.lastDisk.writeSectors)*512) / dt
		util := float64(subSafe(curDisk.ioMs, c.lastDisk.ioMs)) / (dt * 10.0) // ms / (s*1000) * 100
		if util > 100 {
			util = 100
		}
		s.DiskIOUtilPct = util
	}

	// 5. 汇总所选接口，同时上报各自的基线，以便控制面在网卡变化时仍能差分。
	curNICs := readNetDev()
	allNames := make([]string, 0, len(curNICs))
	for name := range curNICs {
		allNames = append(allNames, name)
	}
	selected, partial := linuxBillingNICs("/sys/class/net", allNames, includeNICs)
	s.NetCountersPartial = partial
	sort.Strings(allNames)
	for _, name := range allNames {
		if !selected[name] {
			continue
		}
		nb := curNICs[name]
		var rxBps, txBps float64
		if prev, ok := c.lastNICs[name]; ok && c.hasPrev && dt > 0 {
			rxBps = float64(subSafe(nb.rx, prev.rx)*8) / dt
			txBps = float64(subSafe(nb.tx, prev.tx)*8) / dt
		}
		s.NetRxBps += rxBps
		s.NetTxBps += txBps
		s.NetRxBytesTotal += nb.rx
		s.NetTxBytesTotal += nb.tx
		s.NICs = append(s.NICs, model.NICMetric{
			Name: name, RxBps: rxBps, TxBps: txBps,
			Counters: &model.NICByteCounters{RxBytes: nb.rx, TxBytes: nb.tx},
		})
	}

	// 6. Socket 深度指标
	curTCP, estab := readSNMP()
	s.TCPEstab = estab
	s.SocketsUsed, s.TCPTimeWait, s.UDPInUse = readSockStat()
	if c.hasPrev && dt > 0 {
		s.TCPRetransRate = float64(subSafe(curTCP.retrans, c.lastTCP.retrans)) / dt
		s.TCPInSegsRate = float64(subSafe(curTCP.inSegs, c.lastTCP.inSegs)) / dt
		s.TCPOutSegsRate = float64(subSafe(curTCP.outSegs, c.lastTCP.outSegs)) / dt
		s.TCPListenDrops = float64(subSafe(curTCP.listenDrops, c.lastTCP.listenDrops)) / dt
	}

	// 7. 非线性加权 Health Score
	s.HealthScore, s.HealthCoverage = model.ComputeHealthScore(s.CPUUsedPct, s.MemUsedPct, s.DiskIOUtilPct)

	c.lastTs = now
	c.lastCPU = curCPU
	if hasDisk {
		c.lastDisk = curDisk
	}
	c.lastNICs = curNICs
	c.lastTCP = curTCP
	c.hasPrev = true
	return s, nil
}

// detectRootBlockDevice 精准定位根挂载点 "/" 对应的块设备名（兼容普通 KVM vda/sda 与 PVE LXC /dev/mapper/* -> dm-N）。
func detectRootBlockDevice() string {
	var st syscall.Stat_t
	if err := syscall.Stat("/", &st); err != nil {
		return ""
	}
	major := uint32((st.Dev >> 8) & 0xfff)
	minor := uint32((st.Dev & 0xff) | ((st.Dev >> 12) & 0xfff00))
	f, err := os.Open("/proc/diskstats")
	if err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 14 {
				continue
			}
			mj, _ := strconv.ParseUint(fields[0], 10, 32)
			mn, _ := strconv.ParseUint(fields[1], 10, 32)
			if uint32(mj) == major && uint32(mn) == minor {
				return fields[2]
			}
		}
	}
	// 回退查找 mountinfo 根源设备，并通过 Readlink 将 /dev/mapper/* 解析为 dm-N
	if b, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) >= 10 && f[4] == "/" {
				for i, tok := range f {
					if tok == "-" && i+2 < len(f) {
						return resolveBlockDevName(f[i+2])
					}
				}
			}
		}
	}
	return ""
}

func readCPUTicks() cpuTicks {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTicks{}
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "cpu ") {
			f := strings.Fields(line)
			if len(f) >= 8 {
				parse := func(i int) uint64 {
					if i >= len(f) {
						return 0
					}
					v, _ := strconv.ParseUint(f[i], 10, 64)
					return v
				}
				return cpuTicks{
					user: parse(1), nice: parse(2), sys: parse(3), idle: parse(4),
					iowait: parse(5), irq: parse(6), softirq: parse(7), steal: parse(8),
				}
			}
		}
	}
	return cpuTicks{}
}

func readLoadAvg() (l1, l5, l15 float64) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return
	}
	f := strings.Fields(string(b))
	if len(f) >= 3 {
		l1, _ = strconv.ParseFloat(f[0], 64)
		l5, _ = strconv.ParseFloat(f[1], 64)
		l15, _ = strconv.ParseFloat(f[2], 64)
	}
	return
}

func readUptimeSec() uint64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) >= 1 {
		v, _ := strconv.ParseFloat(f[0], 64)
		return uint64(v)
	}
	return 0
}

func readMemInfo() map[string]uint64 {
	out := make(map[string]uint64)
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 {
			key := strings.TrimSuffix(f[0], ":")
			v, _ := strconv.ParseUint(f[1], 10, 64)
			out[key] = v * 1024 // kB -> bytes
		}
	}
	return out
}

func readDiskTicks(targetDev string) (diskTicks, bool) {
	if targetDev == "" {
		return diskTicks{}, false
	}
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return diskTicks{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 14 && fields[2] == targetDev {
			rs, _ := strconv.ParseUint(fields[5], 10, 64)
			ws, _ := strconv.ParseUint(fields[9], 10, 64)
			ioMs, _ := strconv.ParseUint(fields[12], 10, 64)
			return diskTicks{readSectors: rs, writeSectors: ws, ioMs: ioMs}, true
		}
	}
	return diskTicks{}, false
}

func readNetDev() map[string]nicBytes {
	out := make(map[string]nicBytes)
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		idx := strings.Index(line, ":")
		if idx < 0 {
			continue
		}
		name := strings.TrimSpace(line[:idx])
		f := strings.Fields(line[idx+1:])
		if len(f) >= 9 {
			rx, rxErr := strconv.ParseUint(f[0], 10, 64)
			tx, txErr := strconv.ParseUint(f[8], 10, 64)
			if rxErr == nil && txErr == nil {
				out[name] = nicBytes{rx: rx, tx: tx}
			}
		}
	}
	return out
}

func readSNMP() (tcpCounters, int64) {
	var tc tcpCounters
	var estab int64
	b, err := os.ReadFile("/proc/net/snmp")
	if err != nil {
		return tc, 0
	}
	lines := strings.Split(string(b), "\n")
	for i := 0; i+1 < len(lines); i++ {
		if strings.HasPrefix(lines[i], "Tcp:") && strings.HasPrefix(lines[i+1], "Tcp:") {
			keys := strings.Fields(lines[i])
			vals := strings.Fields(lines[i+1])
			for j := 1; j < len(keys) && j < len(vals); j++ {
				v, _ := strconv.ParseUint(vals[j], 10, 64)
				switch keys[j] {
				case "CurrEstab":
					estab = int64(v)
				case "InSegs":
					tc.inSegs = v
				case "OutSegs":
					tc.outSegs = v
				case "RetransSegs":
					tc.retrans = v
				}
			}
		}
	}
	if b2, err := os.ReadFile("/proc/net/netstat"); err == nil {
		l2 := strings.Split(string(b2), "\n")
		for i := 0; i+1 < len(l2); i++ {
			if strings.HasPrefix(l2[i], "TcpExt:") && strings.HasPrefix(l2[i+1], "TcpExt:") {
				keys := strings.Fields(l2[i])
				vals := strings.Fields(l2[i+1])
				for j := 1; j < len(keys) && j < len(vals); j++ {
					if keys[j] == "ListenDrops" {
						tc.listenDrops, _ = strconv.ParseUint(vals[j], 10, 64)
					}
				}
			}
		}
	}
	return tc, estab
}

func readSockStat() (used, tw, udp int64) {
	b, err := os.ReadFile("/proc/net/sockstat")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == "sockets:" {
			used, _ = strconv.ParseInt(f[2], 10, 64)
		}
		if len(f) >= 7 && f[0] == "TCP:" {
			for i := 1; i+1 < len(f); i += 2 {
				if f[i] == "tw" {
					tw, _ = strconv.ParseInt(f[i+1], 10, 64)
				}
			}
		}
		if len(f) >= 3 && f[0] == "UDP:" {
			udp, _ = strconv.ParseInt(f[2], 10, 64)
		}
	}
	return
}

func readPartitions() []model.PartitionMetric {
	b, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []model.PartitionMetric
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		dev := f[0]
		mp := unescapeProcMountPath(f[1])
		fst := f[2]
		if !strings.HasPrefix(fst, "ext") && fst != "xfs" && fst != "btrfs" && fst != "zfs" && fst != "fuseblk" && fst != "nfs" && fst != "overlay" {
			continue
		}
		if seen[mp] || shouldSkipMountPoint(mp) {
			continue
		}
		seen[mp] = true
		if pm, err := statFS(mp); err == nil && pm.TotalBytes > 0 {
			pm.Device = dev
			pm.FSType = fst
			out = append(out, pm)
		}
	}
	return out
}

func statFS(path string) (model.PartitionMetric, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return model.PartitionMetric{}, err
	}
	tot := st.Blocks * uint64(st.Bsize)
	avail := st.Bavail * uint64(st.Bsize)
	free := st.Bfree * uint64(st.Bsize)
	used := uint64(0)
	if tot > free {
		used = tot - free
	}
	pct := 0.0
	if tot > 0 {
		pct = float64(used) * 100.0 / float64(tot)
	}
	return model.PartitionMetric{
		Mountpoint: path, TotalBytes: tot, AvailBytes: avail, UsedBytes: used, UsedPct: pct,
	}, nil
}

func subSafe(a, b uint64) uint64 {
	if a >= b {
		return a - b
	}
	return 0
}
