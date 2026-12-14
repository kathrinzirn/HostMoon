//go:build darwin

package collector

import (
	"bufio"
	"context"
	"encoding/binary"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"hostmoon/pkg/model"
)

const (
	darwinCPUSnapshotTTL = 15 * time.Second
	darwinCPURestartMin  = time.Second
	darwinCPURestartMax  = 15 * time.Second
)

type darwinCPUSample struct {
	user      float64
	sys       float64
	idle      float64
	used      float64
	updatedAt time.Time
}

type darwinCollector struct {
	staticOnce    sync.Once
	bootID        string
	bootTimeSec   int64
	memTotalBytes uint64

	cpuMu      sync.Mutex
	cpuStarted bool
	closed     bool
	cpuCancel  context.CancelFunc
	cpuDone    chan struct{}
	cpuSnap    atomic.Pointer[darwinCPUSample]

	mu       sync.Mutex
	lastTs   time.Time
	lastNICs map[string][2]uint64
	hasPrev  bool
}

func New() Collector {
	c := &darwinCollector{
		lastNICs: make(map[string][2]uint64),
	}
	c.loadStaticInfo()
	c.ensureCPUSampler()
	return c
}

// Close 停止后台常驻 iostat 采样协程并回收子进程。
func (c *darwinCollector) Close() error {
	c.cpuMu.Lock()
	if c.closed {
		done := c.cpuDone
		c.cpuMu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	c.closed = true
	cancel := c.cpuCancel
	done := c.cpuDone
	c.cpuMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	return nil
}

func (c *darwinCollector) loadStaticInfo() {
	c.staticOnce.Do(func() {
		c.bootID = readDarwinBootID()
		if tv, err := unix.SysctlTimeval("kern.boottime"); err == nil && tv != nil && tv.Sec > 0 {
			c.bootTimeSec = int64(tv.Sec)
		}
		if mem, err := unix.SysctlUint64("hw.memsize"); err == nil && mem > 0 {
			c.memTotalBytes = mem
		}
	})
}

func (c *darwinCollector) ensureCPUSampler() {
	c.cpuMu.Lock()
	defer c.cpuMu.Unlock()
	if c.cpuStarted || c.closed {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	c.cpuCancel = cancel
	c.cpuDone = done
	c.cpuStarted = true
	go func() {
		defer close(done)
		c.runCPUSampler(ctx)
	}()
}

func (c *darwinCollector) runCPUSampler(ctx context.Context) {
	backoff := darwinCPURestartMin
	for ctx.Err() == nil {
		startedAt := time.Now()
		c.streamIOStatCPU(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(startedAt) >= 10*time.Second {
			backoff = darwinCPURestartMin
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > darwinCPURestartMax {
			backoff = darwinCPURestartMax
		}
	}
}

func (c *darwinCollector) streamIOStatCPU(ctx context.Context) {
	cmd := exec.CommandContext(ctx, "iostat", "-C", "-n", "0", "-w", "1")
	cmd.WaitDelay = 500 * time.Millisecond
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	sc := bufio.NewScanner(stdout)
	// 跳过每个 iostat 进程输出的首条数值行（自开机以来的均值），与原 `-c 2` 取第 2 行瞬时值语义保持一致。
	seenFirstData := false
	for sc.Scan() {
		sample, ok := parseDarwinIOStatCPULine(sc.Text())
		if !ok {
			continue
		}
		if !seenFirstData {
			seenFirstData = true
			continue
		}
		sample.updatedAt = time.Now()
		cp := sample
		c.cpuSnap.Store(&cp)
	}
	_ = cmd.Wait()
}

func parseDarwinIOStatCPULine(line string) (darwinCPUSample, bool) {
	f := strings.Fields(line)
	if len(f) < 3 {
		return darwinCPUSample{}, false
	}
	us, e1 := strconv.ParseFloat(f[0], 64)
	sy, e2 := strconv.ParseFloat(f[1], 64)
	id, e3 := strconv.ParseFloat(f[2], 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return darwinCPUSample{}, false
	}
	used := us + sy
	if used > 100 {
		used = 100
	}
	return darwinCPUSample{
		user: us,
		sys:  sy,
		idle: id,
		used: used,
	}, true
}

func (c *darwinCollector) latestCPUSample() (darwinCPUSample, bool) {
	snap := c.cpuSnap.Load()
	if snap == nil || time.Since(snap.updatedAt) > darwinCPUSnapshotTTL {
		return darwinCPUSample{}, false
	}
	return *snap, true
}

func readDarwinBootID() string {
	if id, err := unix.Sysctl("kern.bootsessionuuid"); err == nil {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func readDarwinLoadAvg() (l1, l5, l15 float64, ok bool) {
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(raw) < 24 {
		return 0, 0, 0, false
	}
	// LP64 struct loadavg { uint32_t ldavg[3]; uint32_t pad; uint64_t fscale; }
	ld0 := binary.LittleEndian.Uint32(raw[0:4])
	ld1 := binary.LittleEndian.Uint32(raw[4:8])
	ld2 := binary.LittleEndian.Uint32(raw[8:12])
	fscale := binary.LittleEndian.Uint64(raw[16:24])
	if fscale == 0 {
		return 0, 0, 0, false
	}
	scale := float64(fscale)
	return float64(ld0) / scale, float64(ld1) / scale, float64(ld2) / scale, true
}

func readDarwinVMStat() (freeBytes, cacheBytes uint64, ok bool) {
	out, err := exec.Command("vm_stat").Output()
	if err != nil {
		return 0, 0, false
	}
	pageSize := uint64(16384)
	var freePages, inactivePages, specPages uint64
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "page size of") {
			for _, f := range strings.Fields(line) {
				if v, err := strconv.ParseUint(f, 10, 64); err == nil && v >= 4096 {
					pageSize = v
				}
			}
		} else if strings.HasPrefix(line, "Pages free:") {
			freePages = parseLastUint(line)
		} else if strings.HasPrefix(line, "Pages inactive:") {
			inactivePages = parseLastUint(line)
		} else if strings.HasPrefix(line, "Pages speculative:") {
			specPages = parseLastUint(line)
		}
	}
	return freePages * pageSize, (inactivePages + specPages) * pageSize, true
}

func readDarwinNICBytes(includeNICs []string) (map[string][2]uint64, bool) {
	// 说明：现代 macOS XNU 内核对无私有 network.statistics entitlement 的进程调用 NET_RT_IFLIST2 时，
	// 会将 ifi_ibytes/ifi_obytes 向下量子化到 1 KiB 并截断高 32 位（实测 >4 GiB 网卡总流量会严重回绕失真）。
	// 因此使用系统自带 netstat -ibn 获取完整 64-bit 精确计数，并在 Collect() 锁外与 vm_stat 并发执行（总耗时 ~4.6ms）。
	out, err := exec.Command("netstat", "-ibn").Output()
	if err != nil {
		return nil, false
	}
	return parseDarwinNetstatIBN(string(out), includeNICs), true
}

func (c *darwinCollector) ProbeCapabilities(agentVersion string) model.HostCapabilities {
	c.loadStaticInfo()
	caps := probeCommonCapabilities(agentVersion)
	caps.Virt = "apple-silicon"
	caps.BootID = c.bootID
	caps.MemTotalBytes = c.memTotalBytes
	if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
		caps.Distro = "macOS " + strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("uname", "-r").Output(); err == nil {
		caps.Kernel = strings.TrimSpace(string(out))
	}
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) == nil {
		caps.DiskTotalBytes = st.Blocks * uint64(st.Bsize)
	}
	return caps
}

func (c *darwinCollector) Collect(includeNICs []string) (model.HostMetricSample, error) {
	c.loadStaticInfo()
	c.ensureCPUSampler()

	// 在互斥锁之外执行全部 sysctl / statfs / vm_stat 读取，仅在差分 prev 状态时极短持锁。
	now := time.Now().UTC()
	s := model.HostMetricSample{
		TimestampMs:   now.UnixMilli(),
		BootID:        c.bootID,
		MemTotalBytes: c.memTotalBytes,
		DiskIOUtilPct: -1,
		TCPEstab:      -1,
		TCPTimeWait:   -1,
		SocketsUsed:   -1,
		UDPInUse:      -1,
	}

	var (
		freeBytes, cacheBytes uint64
		vmOK                  bool
		curNICs               map[string][2]uint64
		nicOK                 bool
		wg                    sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		curNICs, nicOK = readDarwinNICBytes(includeNICs)
	}()
	freeBytes, cacheBytes, vmOK = readDarwinVMStat()
	if l1, l5, l15, ok := readDarwinLoadAvg(); ok {
		s.Load1, s.Load5, s.Load15 = l1, l5, l15
	}
	if c.bootTimeSec > 0 && now.Unix() > c.bootTimeSec {
		s.UptimeSec = uint64(now.Unix() - c.bootTimeSec)
	}
	if vmOK {
		s.MemFreeBytes = freeBytes
		s.MemCacheBytes = cacheBytes
		s.MemAvailBytes = s.MemFreeBytes + s.MemCacheBytes
		if s.MemTotalBytes > s.MemAvailBytes {
			s.MemUsedBytes = s.MemTotalBytes - s.MemAvailBytes
		}
		if s.MemTotalBytes > 0 {
			s.MemUsedPct = float64(s.MemUsedBytes) * 100.0 / float64(s.MemTotalBytes)
		}
	}

	// 非阻塞读取后台常驻 iostat 协程维护的最新 CPU 瞬时快照
	if cpu, ok := c.latestCPUSample(); ok {
		s.CPUUserPct = cpu.user
		s.CPUSysPct = cpu.sys
		s.CPUIdlePct = cpu.idle
		s.CPUUsedPct = cpu.used
	}

	// 根分区
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) == nil {
		s.DiskTotalBytes = st.Blocks * uint64(st.Bsize)
		s.DiskAvailBytes = st.Bavail * uint64(st.Bsize)
		if s.DiskTotalBytes > s.DiskAvailBytes {
			s.DiskUsedBytes = s.DiskTotalBytes - s.DiskAvailBytes
		}
		pct := 0.0
		if s.DiskTotalBytes > 0 {
			pct = float64(s.DiskUsedBytes) * 100.0 / float64(s.DiskTotalBytes)
		}
		s.Partitions = []model.PartitionMetric{{
			Device: "apfs", Mountpoint: "/", FSType: "apfs",
			TotalBytes: s.DiskTotalBytes, AvailBytes: s.DiskAvailBytes, UsedBytes: s.DiskUsedBytes,
			UsedPct: pct,
		}}
	}

	wg.Wait()
	// 网卡累计字节（锁外并发读取 64-bit 精确计数）
	s.NetCountersPartial = !nicOK || len(curNICs) == 0 || len(curNICs) < len(includeNICs)
	if nicOK {
		s.NICs = make([]model.NICMetric, 0, len(curNICs))
		c.mu.Lock()
		dt := now.Sub(c.lastTs).Seconds()
		for name, counters := range curNICs {
			rx, tx := counters[0], counters[1]
			var rxBps, txBps float64
			if prev, exists := c.lastNICs[name]; exists && c.hasPrev && dt > 0 {
				if rx >= prev[0] {
					rxBps = float64(rx-prev[0]) * 8 / dt
				}
				if tx >= prev[1] {
					txBps = float64(tx-prev[1]) * 8 / dt
				}
			}
			s.NetRxBps += rxBps
			s.NetTxBps += txBps
			s.NetRxBytesTotal += rx
			s.NetTxBytesTotal += tx
			s.NICs = append(s.NICs, model.NICMetric{
				Name: name, RxBps: rxBps, TxBps: txBps,
				Counters: &model.NICByteCounters{RxBytes: rx, TxBytes: tx},
			})
		}
		if !c.hasPrev || !now.Before(c.lastTs) {
			c.lastNICs = curNICs
			c.lastTs = now
			c.hasPrev = true
		}
		c.mu.Unlock()
	}

	s.HealthScore, s.HealthCoverage = model.ComputeHealthScore(s.CPUUsedPct, s.MemUsedPct, -1)
	return s, nil
}

func parseLastUint(line string) uint64 {
	f := strings.Fields(line)
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseUint(strings.TrimSuffix(f[len(f)-1], "."), 10, 64)
	return v
}
