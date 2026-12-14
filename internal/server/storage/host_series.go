package storage

import (
	"cmp"
	"path/filepath"
	"slices"
	"time"

	"hostmoon/pkg/model"
)

type HostSeries struct {
	Series  []model.HostMetricSample `json:"series"`
	Summary HostSeriesSummary        `json:"summary"`
}

type HostSeriesSummary struct {
	Resolution   string             `json:"resolution"`
	SampleCount  int                `json:"sample_count"`
	SourcePoints int                `json:"source_points"`
	Peak         map[string]float64 `json:"peak"`
	PeakTime     map[string]int64   `json:"peak_ts_ms,omitempty"`
	PeakBucket   map[string]int64   `json:"-"`       // 时间线可定位聚合桶，但不能将桶起点当作精确采样时间
	Partial      bool               `json:"partial"` // 含未记录逐项峰值的历史桶或无法裁剪的边界桶
}

// 只保留有限的均匀分布候选点、首尾点和各项极值所在的真实样本。统计先于抽样。
type hostSampler struct {
	limit, stride int
	points        []model.HostMetricSample
	last          model.HostMetricSample
	peak          hostPeaks
	winners       [len(hostPeakKeys)]model.HostMetricSample
	meta          HostSeriesSummary
}

func (c *hostSampler) add(s model.HostMetricSample, peak hostPeaks, n int, resolution string) {
	if c.meta.Resolution == "" {
		c.meta.Resolution = resolution
	} else if c.meta.Resolution != resolution {
		c.meta.Resolution = "mixed"
	}
	for i, v := range peak {
		if c.meta.SourcePoints == 0 || v > c.peak[i] {
			c.peak[i], c.winners[i] = v, s
		}
	}
	if c.meta.SourcePoints%c.stride == 0 {
		c.points = append(c.points, s)
		if len(c.points)/2 >= c.limit {
			for i := range len(c.points) / 2 {
				c.points[i] = c.points[i*2]
			}
			c.points = c.points[:len(c.points)/2]
			c.stride *= 2
		}
	}
	c.last = s
	c.meta.SourcePoints++
	c.meta.SampleCount += n
}

func compareHostTime(a, b model.HostMetricSample) int {
	return cmp.Compare(a.TimestampMs, b.TimestampMs)
}

func (c *hostSampler) finish() HostSeries {
	c.meta.Peak = make(map[string]float64, len(c.peak))
	if c.meta.SourcePoints == 0 {
		return HostSeries{Series: []model.HostMetricSample{}, Summary: c.meta}
	}
	c.meta.PeakBucket = make(map[string]int64, len(c.peak))
	if c.meta.Resolution == "raw" {
		c.meta.PeakTime = c.meta.PeakBucket
	}
	for i, v := range c.peak {
		key := hostPeakKeys[i]
		c.meta.Peak[key] = v
		if v >= 0 {
			c.meta.PeakBucket[key] = c.winners[i].TimestampMs
		}
	}
	if c.meta.SourcePoints <= c.limit {
		return HostSeries{c.points, c.meta}
	}
	out := make([]model.HostMetricSample, 0, c.limit)
	seen := make(map[int64]bool, len(c.winners)+2)
	reserve := func(s model.HostMetricSample) {
		if len(out) < c.limit && !seen[s.TimestampMs] {
			out = append(out, s)
			seen[s.TimestampMs] = true
		}
	}
	reserve(c.last)
	reserve(c.points[0])
	for _, s := range c.winners {
		reserve(s)
	}
	rest := slices.DeleteFunc(c.points, func(s model.HostMetricSample) bool { return seen[s.TimestampMs] })
	count := min(len(rest), c.limit-len(out))
	for i := range count {
		out = append(out, rest[(2*i+1)*len(rest)/(2*count)])
	}
	slices.SortFunc(out, compareHostTime)
	return HostSeries{out, c.meta}
}

func (m *MetricsStore) QueryHostSeries(hostID string, fromMs, toMs int64, maxPoints int) ([]model.HostMetricSample, error) {
	window, err := m.QueryHostWindow(hostID, fromMs, toMs, maxPoints)
	return window.Series, err
}

// QueryHostWindow 保留短窗口的原始快照，长窗口流式读取聚合，并合并未刷盘的样本。
func (m *MetricsStore) QueryHostWindow(hostID string, fromMs, toMs int64, maxPoints int) (HostSeries, error) {
	if err := model.SafeHostID(hostID); err != nil {
		return HostSeries{}, err
	}
	if maxPoints <= 0 {
		maxPoints = 1000
	}
	dir := filepath.Join("hosts", hostID)
	for attempt := 0; ; attempt++ {
		// 仅在连续撞上刷盘提交的少数查询中串行，避免重复统计在途样本。
		if attempt == 2 {
			lock := m.hostWriteLock(hostID)
			lock.Lock()
			defer lock.Unlock()
		}
		fl, pd, gen, _, _ := m.snapshotHostMemRaw(hostID)
		mem := append(fl, pd...)
		slices.SortStableFunc(mem, compareHostTime)
		pending := mem[:0]
		for i, s := range mem {
			if s.TimestampMs < fromMs || s.TimestampMs > toMs || i+1 < len(mem) && mem[i+1].TimestampMs == s.TimestampMs {
				continue
			}
			pending = append(pending, s)
		}
		sampler := hostSampler{limit: maxPoints, stride: 1, points: make([]model.HostMetricSample, 0, 2*min(maxPoints, 1024))}
		span := toMs - fromMs
		if span > 48*3600000 {
			step := int64(60000)
			if span > 14*24*3600000 {
				step = 3600000
			}
			if len(fl) > 0 && attempt < 2 {
				continue
			}
			if err := m.streamHostRollups(dir, fromMs, toMs, step, pending, &sampler); err != nil {
				return HostSeries{}, err
			}
			if len(pending) > 0 && attempt < 2 {
				m.hostBufMu.Lock()
				changed := gen != m.hostRollupCommitGen[hostID] || m.hostFlushing[hostID] > 0
				m.hostBufMu.Unlock()
				if changed {
					continue
				}
			}
			return sampler.finish(), nil
		}
		rawDays := make(map[string]struct{})
		memTimes := make(map[int64]struct{}, len(pending))
		for _, s := range pending {
			memTimes[s.TimestampMs] = struct{}{}
		}
		for _, day := range enumerateUTCDays(fromMs, toMs) {
			lo, hi := dayBoundsMs(day, fromMs, toMs)
			end := 0
			for end < len(pending) && pending[end].TimestampMs <= hi {
				end++
			}
			memDay := pending[:end]
			pending = pending[end:]
			rel := filepath.Join(dir, "raw_"+day+".db")
			if !m.hasShard(rel) && len(memDay) == 0 {
				if err := m.streamHostRollups(dir, lo, hi, 60000, nil, &sampler); err != nil {
					return HostSeries{}, err
				}
				continue
			}
			rawDays[day] = struct{}{}
			err := m.streamHostRaw(rel, lo, hi, memDay, func(s model.HostMetricSample) {
				sampler.add(s, peaksFor(&s), 1, "raw")
			})
			if err != nil {
				return HostSeries{}, err
			}
		}
		window := sampler.finish()
		if len(rawDays) > 0 && len(window.Series) > 0 {
			m.backfillHostRawExtras(hostID, rawDays, memTimes, window.Series)
		}
		return window, nil
	}
}

const hostRawSelect = `SELECT ts_ms, cpu_used, cpu_user, cpu_sys, cpu_iowait, cpu_irq, cpu_other, cpu_idle,
			load1, load5, load15, uptime_sec, mem_total, mem_used, mem_cache, mem_free, mem_avail, mem_used_pct, swap_total, swap_used,
			disk_total, disk_used, disk_avail, disk_read_bps, disk_write_bps, disk_io_util,
			net_rx_bps, net_tx_bps, net_rx_total, net_tx_total,
			tcp_estab, tcp_tw, tcp_retrans, tcp_in, tcp_out, tcp_drops, sockets_used, udp_inuse,
			health_score, health_cov`

func hostRawDest(s *model.HostMetricSample) []any {
	return []any{
		&s.TimestampMs, &s.CPUUsedPct, &s.CPUUserPct, &s.CPUSysPct, &s.CPUIOWaitPct, &s.CPUIRQPct, &s.CPUOtherPct, &s.CPUIdlePct,
		&s.Load1, &s.Load5, &s.Load15, &s.UptimeSec,
		&s.MemTotalBytes, &s.MemUsedBytes, &s.MemCacheBytes, &s.MemFreeBytes, &s.MemAvailBytes, &s.MemUsedPct, &s.SwapTotal, &s.SwapUsed,
		&s.DiskTotalBytes, &s.DiskUsedBytes, &s.DiskAvailBytes, &s.DiskReadBps, &s.DiskWriteBps, &s.DiskIOUtilPct,
		&s.NetRxBps, &s.NetTxBps, &s.NetRxBytesTotal, &s.NetTxBytesTotal,
		&s.TCPEstab, &s.TCPTimeWait, &s.TCPRetransRate, &s.TCPInSegsRate, &s.TCPOutSegsRate, &s.TCPListenDrops, &s.SocketsUsed, &s.UDPInUse,
		&s.HealthScore, &s.HealthCoverage,
	}
}

func (m *MetricsStore) streamHostRaw(rel string, fromMs, toMs int64, mem []model.HostMetricSample, emit func(model.HostMetricSample)) error {
	if m.hasShard(rel) {
		entry, err := m.acquireDB(rel, "", false)
		if err != nil {
			return err
		}
		defer m.releaseDB(entry)
		rows, err := entry.db.Query(hostRawSelect+` FROM host_raw WHERE ts_ms>=? AND ts_ms<=? ORDER BY ts_ms`, fromMs, toMs)
		if err != nil {
			return err
		}
		defer rows.Close()
		var s model.HostMetricSample
		dest := hostRawDest(&s)
		for rows.Next() {
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			for len(mem) > 0 && mem[0].TimestampMs < s.TimestampMs {
				emit(mem[0])
				mem = mem[1:]
			}
			if len(mem) > 0 && mem[0].TimestampMs == s.TimestampMs {
				emit(mem[0])
				mem = mem[1:]
			} else {
				emit(s)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	for _, s := range mem {
		emit(s)
	}
	return nil
}

var hostRollupSelect = func() string {
	q := "SELECT " + hostRollupFields + `,
		COALESCE(load1,-1),COALESCE(load15,-1),COALESCE(disk_read_bps,-1),COALESCE(disk_write_bps,-1),
		COALESCE(disk_samples,CASE WHEN disk_io_util>=0 THEN samples ELSE 0 END),COALESCE(sockets_used,-1),COALESCE(udp_inuse,-1),peak_cpu_used_pct IS NULL`
	for _, key := range hostPeakKeys {
		q += ",COALESCE(peak_" + key + ",-1)"
	}
	return q + " FROM host_rollup_"
}()

func (m *MetricsStore) streamHostRollups(dir string, lo, hi, step int64, mem []model.HostMetricSample, out *hostSampler) error {
	res := "1m"
	if step == 3600000 {
		res = "1h"
	}
	start, end := lo/step*step, hi/step*step
	// 半个桶只在原始分片仍在时重算，避免窗口外的尖峰影响结果。
	edges := map[int64]*hostRollupAgg{}
	for _, ts := range []int64{start, end} {
		if ts >= lo && ts+step-1 <= hi || edges[ts] != nil {
			continue
		}
		rel := filepath.Join(dir, "raw_"+time.UnixMilli(ts).UTC().Format("20060102")+".db")
		if !m.hasShard(rel) {
			continue
		}
		edge := &hostRollupAgg{bucketMs: max(ts, lo)}
		if err := m.streamHostRaw(rel, max(ts, lo), min(ts+step-1, hi), nil, edge.add); err != nil {
			return err
		}
		edges[ts] = edge
	}
	emit := func(a *hostRollupAgg) {
		ts := a.bucketMs
		if edge := edges[ts]; edge != nil {
			a = edge
		} else if a.samples > 0 && (ts < lo || ts+step-1 > hi) {
			out.meta.Partial = true
		}
		for len(mem) > 0 && mem[0].TimestampMs/step*step == ts {
			a.add(mem[0])
			mem = mem[1:]
		}
		if a.samples > 0 {
			out.meta.Partial = out.meta.Partial || a.partial
			out.add(a.sample, a.peak, a.samples, res)
		}
	}
	emitBefore := func(ts int64) {
		for len(mem) > 0 && mem[0].TimestampMs/step*step < ts {
			emit(&hostRollupAgg{bucketMs: mem[0].TimestampMs / step * step})
		}
	}
	path := filepath.Join(dir, "rollup.db")
	if m.hasShard(path) {
		entry, err := m.acquireDB(path, "", true)
		if err != nil {
			return err
		}
		defer m.releaseDB(entry)
		rows, err := entry.db.Query(hostRollupSelect+res+" WHERE bucket_ms BETWEEN ? AND ? ORDER BY bucket_ms", start, end)
		if err != nil {
			return err
		}
		defer rows.Close()
		var a hostRollupAgg
		s := &a.sample
		dest := []any{&a.bucketMs, &a.samples, &s.CPUUsedPct, &s.CPUUserPct, &s.CPUSysPct, &s.CPUIOWaitPct, &s.Load5, &s.MemUsedPct, &s.NetRxBps, &s.NetTxBps, &s.HealthScore, &s.TCPEstab, &s.TCPTimeWait, &s.DiskIOUtilPct,
			&s.Load1, &s.Load15, &s.DiskReadBps, &s.DiskWriteBps, &a.diskSamples, &s.SocketsUsed, &s.UDPInUse, &a.partial}
		for i := range a.peak {
			dest = append(dest, &a.peak[i])
		}
		hasRows := false
		for rows.Next() {
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			hasRows = true
			s.TimestampMs = a.bucketMs
			if a.partial {
				a.peak = peaksFor(s)
			}
			emitBefore(a.bucketMs)
			emit(&a)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !hasRows && step == 60000 && len(mem) == 0 {
			return m.streamHostRollups(dir, lo, hi, 3600000, nil, out)
		}
	}
	emitBefore(end + step)
	return nil
}
