package storage

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"hostmoon/pkg/model"
)

// 使用同一组峰值名称生成聚合列、扫描目标和对外摘要，读写顺序保持一致。
var hostPeakKeys = [...]string{
	"cpu_used_pct", "mem_used_pct", "net_rx_bps", "net_tx_bps", "disk_io_util_pct", "tcp_estab",
	"disk_read_bps", "disk_write_bps", "disk_total_bps", "load1", "load5",
}

type hostPeaks [len(hostPeakKeys)]float64

func peaksFor(s *model.HostMetricSample) hostPeaks {
	read, write := s.DiskReadBps, s.DiskWriteBps
	total := read + write
	if read < 0 || write < 0 || s.DiskIOUtilPct < 0 && total == 0 {
		read, write, total = -1, -1, -1
	}
	return hostPeaks{s.CPUUsedPct, s.MemUsedPct, s.NetRxBps, s.NetTxBps, s.DiskIOUtilPct, float64(s.TCPEstab),
		read, write, total, s.Load1, s.Load5}
}

const hostRollupBase = `bucket_ms INTEGER PRIMARY KEY, samples INTEGER NOT NULL, cpu_used REAL,
	cpu_user_pct REAL NOT NULL DEFAULT 0, cpu_sys_pct REAL NOT NULL DEFAULT 0, cpu_iowait_pct REAL NOT NULL DEFAULT 0,
	load5 REAL, mem_used_pct REAL, disk_io_util REAL, net_rx_bps REAL, net_tx_bps REAL, tcp_estab INTEGER, tcp_tw INTEGER, health_score REAL`

var hostRollupExtra = func() []string {
	cols := []string{"load1 REAL", "load15 REAL", "disk_read_bps REAL", "disk_write_bps REAL", "disk_samples INTEGER", "sockets_used INTEGER", "udp_inuse INTEGER"}
	for _, name := range hostPeakKeys {
		cols = append(cols, "peak_"+name+" REAL")
	}
	return cols
}()

var hostRollupSchema = "(" + hostRollupBase + "," + strings.Join(hostRollupExtra, ",") + ");"

// 旧桶的新增列保持 NULL。迁移和读列清单在同一事务中进行，避免并发打开重复加列。
func ensureHostRollupSchema(db *sql.DB) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	cols := append([]string{"cpu_user_pct REAL NOT NULL DEFAULT 0", "cpu_sys_pct REAL NOT NULL DEFAULT 0", "cpu_iowait_pct REAL NOT NULL DEFAULT 0"}, hostRollupExtra...)
	ready := true
	for _, table := range []string{"host_rollup_1m", "host_rollup_1h"} {
		rows, err := tx.Query("SELECT name FROM pragma_table_info(?)", table)
		if err != nil {
			return false, err
		}
		existing := make(map[string]bool)
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return false, err
			}
			existing[strings.ToLower(name)] = true
		}
		if err := rows.Err(); err != nil {
			return false, err
		}
		if len(existing) == 0 {
			ready = false
			continue
		}
		for _, spec := range cols {
			name, _, _ := strings.Cut(spec, " ")
			if !existing[name] {
				if _, err := tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + spec); err != nil {
					return false, err
				}
			}
		}
	}
	if ready {
		if err := ensureBillingSchema(tx); err != nil {
			return false, err
		}
	}
	return ready, tx.Commit()
}

// 内存中的未提交样本和落盘时使用相同的均值、峰值及末值语义。
type hostRollupAgg struct {
	bucketMs             int64
	samples, diskSamples int
	sample               model.HostMetricSample
	peak                 hostPeaks
	partial              bool
}

func (a *hostRollupAgg) add(s model.HostMetricSample) {
	v := &a.sample
	peak := peaksFor(&s)
	if a.samples == 0 {
		a.peak = peak
		v.TimestampMs = a.bucketMs
		v.DiskIOUtilPct, v.DiskReadBps, v.DiskWriteBps = -1, -1, -1
	}
	for i, x := range peak {
		a.peak[i] = max(a.peak[i], x)
	}
	avg := func(dst *float64, x float64, n int) {
		*dst += (x - *dst) / float64(n+1)
	}
	avg(&v.CPUUsedPct, s.CPUUsedPct, a.samples)
	avg(&v.CPUUserPct, s.CPUUserPct, a.samples)
	avg(&v.CPUSysPct, s.CPUSysPct, a.samples)
	avg(&v.CPUIOWaitPct, s.CPUIOWaitPct, a.samples)
	if !a.partial {
		avg(&v.Load1, s.Load1, a.samples)
		avg(&v.Load15, s.Load15, a.samples)
	}
	avg(&v.Load5, s.Load5, a.samples)
	avg(&v.MemUsedPct, s.MemUsedPct, a.samples)
	avg(&v.NetRxBps, s.NetRxBps, a.samples)
	avg(&v.NetTxBps, s.NetTxBps, a.samples)
	avg(&v.HealthScore, s.HealthScore, a.samples)
	if s.DiskIOUtilPct >= 0 {
		avg(&v.DiskIOUtilPct, s.DiskIOUtilPct, a.diskSamples)
		if !a.partial {
			avg(&v.DiskReadBps, s.DiskReadBps, a.diskSamples)
			avg(&v.DiskWriteBps, s.DiskWriteBps, a.diskSamples)
		}
		a.diskSamples++
	}
	v.TCPEstab, v.TCPTimeWait = s.TCPEstab, s.TCPTimeWait
	v.SocketsUsed, v.UDPInUse = s.SocketsUsed, s.UDPInUse
	a.samples++
}

const hostRollupFields = "bucket_ms,samples,cpu_used,cpu_user_pct,cpu_sys_pct,cpu_iowait_pct,load5,mem_used_pct,net_rx_bps,net_tx_bps,health_score,tcp_estab,tcp_tw,disk_io_util"

var hostRollupUpsert = func() string {
	cols := hostRollupFields
	for _, spec := range hostRollupExtra {
		name, _, _ := strings.Cut(spec, " ")
		cols += "," + name
	}
	q := " (" + cols + ") VALUES (?" + strings.Repeat(",?", strings.Count(cols, ",")) + ") ON CONFLICT(bucket_ms) DO UPDATE SET "
	for _, c := range []string{"cpu_used", "cpu_user_pct", "cpu_sys_pct", "cpu_iowait_pct", "load1", "load5", "load15", "mem_used_pct", "net_rx_bps", "net_tx_bps", "health_score"} {
		q += fmt.Sprintf("%[1]s=(%[1]s*samples+excluded.%[1]s*excluded.samples)/(samples+excluded.samples),", c)
	}
	// 按可观测的磁盘样本数加权，缺测不会稀释均值。
	for _, c := range []string{"disk_io_util", "disk_read_bps", "disk_write_bps"} {
		q += fmt.Sprintf("%[1]s=CASE WHEN disk_samples IS NULL OR excluded.disk_samples=0 THEN %[1]s WHEN disk_samples=0 THEN excluded.%[1]s ELSE (%[1]s*disk_samples+excluded.%[1]s*excluded.disk_samples)/(disk_samples+excluded.disk_samples) END,", c)
	}
	for _, c := range hostPeakKeys {
		q += fmt.Sprintf("peak_%[1]s=MAX(peak_%[1]s,excluded.peak_%[1]s),", c)
	}
	return q + `samples=samples+excluded.samples, disk_samples=disk_samples+excluded.disk_samples,
		tcp_estab=excluded.tcp_estab, tcp_tw=excluded.tcp_tw, sockets_used=excluded.sockets_used, udp_inuse=excluded.udp_inuse`
}()

func applyHostRollupAggs(tx *sql.Tx, table string, aggs map[int64]*hostRollupAgg) error {
	stmt, err := tx.Prepare("INSERT INTO " + table + hostRollupUpsert)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, a := range aggs {
		s := &a.sample
		args := []any{a.bucketMs, a.samples, s.CPUUsedPct, s.CPUUserPct, s.CPUSysPct, s.CPUIOWaitPct,
			s.Load5, s.MemUsedPct, s.NetRxBps, s.NetTxBps, s.HealthScore, s.TCPEstab, s.TCPTimeWait, s.DiskIOUtilPct,
			s.Load1, s.Load15, s.DiskReadBps, s.DiskWriteBps, a.diskSamples, s.SocketsUsed, s.UDPInUse}
		args = slices.Grow(args, len(a.peak))
		for _, v := range a.peak {
			args = append(args, v)
		}
		if _, err := stmt.Exec(args...); err != nil {
			return err
		}
	}
	return nil
}
