package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

// 每台主机的 rollup.db 只有一个游标，和 billing_5m 同事务提交。
// 旧库无游标时从第一条新样本建立基线，不从缺少 boot_id 和接口信息的 raw 猜测。
type prevNetCounter struct {
	TsMs, SeenMs int64
	BootID       string
	UptimeSec    uint64
	Rx, Tx       uint64
	NICs         map[string]*model.NICByteCounters
	Partial      bool
	resumed      bool
}

func ensureBillingSchema(tx *sql.Tx) error {
	// 回滚到旧版后，旧写入方只更新计费桶。此时丢弃过期基线，避免再次升级时重复差分。
	// 新版在所有桶写完后，在同一事务内保存与本批次一致的游标。
	if _, err := tx.Exec(billingDDL + billingMinutesDDL + `CREATE TABLE IF NOT EXISTS billing_cursor (
		id INTEGER PRIMARY KEY CHECK(id=1), data_json TEXT NOT NULL);
		CREATE TRIGGER IF NOT EXISTS billing_cursor_insert AFTER INSERT ON billing_5m
		BEGIN DELETE FROM billing_cursor WHERE id=1; END;
		CREATE TRIGGER IF NOT EXISTS billing_cursor_update AFTER UPDATE ON billing_5m
		BEGIN DELETE FROM billing_cursor WHERE id=1; END;`); err != nil {
		return err
	}
	var hasColumn bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('billing_5m')
		WHERE name='incomplete_intervals')`).Scan(&hasColumn); err != nil {
		return err
	}
	if !hasColumn {
		_, err := tx.Exec(`ALTER TABLE billing_5m ADD COLUMN incomplete_intervals INTEGER NOT NULL DEFAULT 0`)
		return err
	}
	return nil
}

func readBillingCursor(db *sql.DB) (prevNetCounter, error) {
	var prev prevNetCounter
	var raw []byte
	err := db.QueryRow(`SELECT data_json FROM billing_cursor WHERE id=1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return prev, nil
	}
	if err != nil {
		return prev, err
	}
	if err := json.Unmarshal(raw, &prev); err != nil {
		return prev, err
	}
	prev.resumed = true
	return prev, nil
}

func saveBillingCursor(tx *sql.Tx, prev prevNetCounter) error {
	raw, err := json.Marshal(prev)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT OR REPLACE INTO billing_cursor(id,data_json) VALUES(1,?)`, string(raw))
	return err
}

// 新 Agent 按两次观测的接口交集差分。旧 Agent 只上报主机总计数，必须核对完整接口集合。
func counterDelta(prev, cur prevNetCounter) (rx, tx uint64, complete bool) {
	complete = len(cur.NICs) == len(prev.NICs)
	perNIC := len(cur.NICs) > 0
	for name, now := range cur.NICs {
		before, ok := prev.NICs[name]
		if !ok {
			complete = false
			continue
		}
		if now == nil || before == nil {
			perNIC = false
			continue
		}
		if now.RxBytes < before.RxBytes || now.TxBytes < before.TxBytes {
			complete = false
			continue
		}
		rx += now.RxBytes - before.RxBytes
		tx += now.TxBytes - before.TxBytes
	}
	if perNIC {
		return rx, tx, complete
	}
	if !complete || cur.Rx < prev.Rx || cur.Tx < prev.Tx {
		return 0, 0, false
	}
	return cur.Rx - prev.Rx, cur.Tx - prev.Tx, true
}

type billingBuckets map[int64]*billingBucketAgg

func (b billingBuckets) at(ms int64) *billingBucketAgg {
	key := ms / billingBucketMs * billingBucketMs
	if b[key] == nil {
		b[key] = &billingBucketAgg{bucketMs: key}
	}
	return b[key]
}

// 已刷盘和待写快照共用同一路径。SeenMs 消除重放，TsMs 保留最近一次有效采样。
func (b billingBuckets) add(prev prevNetCounter, s model.HostMetricSample) prevNetCounter {
	ts := s.TimestampMs
	if ts <= prev.SeenMs {
		return prev
	}
	if len(s.NICs) == 0 && (s.NetCountersPartial || s.NetRxBytesTotal == 0 && s.NetTxBytesTotal == 0) {
		b.at(ts).addMinute(ts, billingCounts{samples: 1, incomplete: 1})
		prev.SeenMs = ts
		return prev
	}
	cur := prevNetCounter{TsMs: ts, SeenMs: ts, BootID: s.BootID, UptimeSec: s.UptimeSec,
		Rx: s.NetRxBytesTotal, Tx: s.NetTxBytesTotal, Partial: s.NetCountersPartial}
	if len(s.NICs) > 0 {
		cur.NICs = make(map[string]*model.NICByteCounters, len(s.NICs))
		for _, nic := range s.NICs {
			cur.NICs[nic.Name] = nic.Counters
		}
	}
	if prev.TsMs == 0 || ts-prev.TsMs > maxBillingGapMs || !isSameBootSession(prev, s) {
		part := billingCounts{samples: 1}
		if prev.SeenMs != 0 || cur.Partial {
			part.incomplete++
		}
		b.at(ts).addMinute(ts, part)
		return cur
	}
	rx, tx, complete := counterDelta(prev, cur)
	complete = complete && !prev.Partial && !cur.Partial && prev.SeenMs == prev.TsMs
	for _, d := range distributeBillingInterval(prev.TsMs, ts, rx, tx) {
		part := billingCounts{rxBytes: d.rxBytes, txBytes: d.txBytes, samples: 1}
		if complete {
			part.coveredMs = d.coveredMs
		} else if d.bucketMs == (ts-1)/billingMinuteMs*billingMinuteMs {
			part.incomplete++
		}
		b.at(d.bucketMs).addMinute(d.bucketMs, part)
	}
	return cur
}

type cachedBillingSummary struct {
	firstMs, bucketMs, cachedNowMs int64
	includesPending                bool
	lastPrev                       prevNetCounter
	first, current                 billingBucketAgg
	ranks                          [3]p95Rank
	summary                        model.BillingSummary
}

// 账期首尾两个桶会随时间或新样本变化。只缓存中间 n 个整桶的 P95 附近
// 五个次序统计量，插入至多两个值后新的 P95 仍在这段范围内。
type p95Rank struct {
	n, offset, count int
	near             [5]float64
}

func p95Index(n int) int { return (95*n+99)/100 - 1 }

func rankForP95(vals []float64) p95Rank {
	n := len(vals)
	if n == 0 {
		return p95Rank{}
	}
	k := p95Index(n)
	lo, hi := max(0, k-2), min(n, k+3)
	quickselectFloat64(vals, lo)
	quickselectFloat64(vals[lo:], hi-lo-1)
	r := p95Rank{n: n, offset: lo, count: hi - lo}
	copy(r.near[:], vals[lo:hi])
	return r
}

func (r p95Rank) withEdges(edges []float64) float64 {
	if r.n+len(edges) == 0 {
		return 0
	}
	var buf [7]float64
	copy(buf[:], r.near[:r.count])
	copy(buf[r.count:], edges)
	sort.Float64s(buf[:r.count+len(edges)])
	return buf[p95Index(r.n+len(edges))-r.offset]
}

func (b billingCounts) rates() [3]float64 {
	rx := float64(b.rxBytes) * 8 / billingBucketS / 1e6
	tx := float64(b.txBytes) * 8 / billingBucketS / 1e6
	return [3]float64{rx, tx, max(rx, tx)}
}

func (b billingCounts) count(r *model.BillingSummary) {
	r.RxBytes += b.rxBytes
	r.TxBytes += b.txBytes
	r.CoveredMs += b.coveredMs
	r.IncompleteIntervals += b.incomplete
	r.ObservedBuckets++
}

func (c *cachedBillingSummary) addEdge(a *billingBucketAgg) bool {
	switch a.bucketMs {
	case c.firstMs:
		c.first.merge(a)
	case c.bucketMs:
		c.current.merge(a)
	default:
		return false
	}
	return true
}

func (c cachedBillingSummary) result(h model.Host, start, end, now int64) model.BillingSummary {
	r := c.summary
	r.HostID, r.Cycle = h.ID, h.Billing.Cycle
	r.PeriodStartMs, r.PeriodEndMs = start, end
	unit := 1e9
	if h.Billing.UseBinaryUnit {
		unit = 1024 * 1024 * 1024
	}
	r.QuotaBytes = uint64(h.Billing.QuotaGB * unit)
	r.ExpectedBuckets = max(1, int((now-c.firstMs+billingBucketMs-1)/billingBucketMs))
	var edges [3][2]float64
	edgeCount := 0
	for _, edge := range []*billingBucketAgg{&c.first, &c.current} {
		if edge.samples == 0 {
			continue
		}
		// 常规查询所有已提交增量均不晚于 now，不能对活跃分钟再次按比例打折。
		until := edge.bucketMs + billingBucketMs
		if c.lastPrev.SeenMs > now {
			until = min(until, now)
		}
		data, estimate := edge.within(start, until)
		if estimate != nil && r.BoundaryEstimate == nil {
			r.BoundaryEstimate = estimate
		}
		if data.samples == 0 || now <= start {
			continue
		}
		data.count(&r)
		for i, v := range data.rates() {
			edges[i][edgeCount] = v
		}
		edgeCount++
	}
	if now > start {
		r.EffectiveCoveragePct = math.Round(min(1.0, float64(r.CoveredMs)/float64(now-start))*10000) / 100
	}
	var rates [3]float64
	for i, rank := range c.ranks {
		rates[i] = rank.withEdges(edges[i][:edgeCount])
	}
	r.RxP95Mbps, r.TxP95Mbps = rates[0], rates[1]
	switch h.Billing.P95Mode {
	case "max_per_bucket":
		r.BilledP95Mbps = rates[2]
	case "tx_only":
		r.BilledP95Mbps = r.TxP95Mbps
	case "rx_only":
		r.BilledP95Mbps = r.RxP95Mbps
	default:
		r.BilledP95Mbps = max(r.TxP95Mbps, r.RxP95Mbps)
	}
	finalizeBillingDerivedFields(&r, h.Billing.BillingMode)
	return r
}

// 缓冲区只追加，已发布部分不可变。正常顺序只读原切片，乱序批次才复制排序。
func (c *cachedBillingSummary) pending(fl, pd []model.HostMetricSample, now int64) billingBuckets {
	samples := pd
	if len(fl) != 0 {
		samples = append(fl[:len(fl):len(fl)], pd...)
	}
	less := func(i, j int) bool { return samples[i].TimestampMs < samples[j].TimestampMs }
	if !sort.SliceIsSorted(samples, less) {
		samples = append([]model.HostMetricSample(nil), samples...)
		sort.SliceStable(samples, less)
	}
	var delta billingBuckets
	for _, s := range samples {
		if s.TimestampMs > now {
			break
		}
		if s.TimestampMs > c.lastPrev.SeenMs {
			if delta == nil {
				delta = make(billingBuckets)
			}
			c.lastPrev = delta.add(c.lastPrev, s)
		}
	}
	return delta
}

// 首尾边界桶可直接更新。补写到中间已封口桶时才需要重新计算。
func (c *cachedBillingSummary) mergeCurrent(delta billingBuckets) bool {
	for key, a := range delta {
		if key < c.firstMs {
			continue
		}
		if !c.addEdge(a) {
			return false
		}
	}
	return true
}

// 仅在 SQLite 已成功提交后调用。缓存始终对应已提交基线，查询时在副本上叠加内存增量。
func (m *MetricsStore) advanceBillingCacheLocked(id string, delta billingBuckets, prev prevNetCounter) {
	c, ok := m.billingCache[id]
	if !ok {
		return
	}
	if c.includesPending || !c.mergeCurrent(delta) {
		delete(m.billingCache, id)
		return
	}
	c.lastPrev = prev
	m.billingCache[id] = c
}

func (m *MetricsStore) cachedBill(id string, firstMs, bucketMs, now int64) (cachedBillingSummary, bool) {
	m.hostBufMu.Lock()
	c, ok := m.billingCache[id]
	fl, pd := m.hostFlushingBatch[id], m.hostPending[id]
	m.hostBufMu.Unlock()
	if !ok || c.bucketMs != bucketMs || c.firstMs != firstMs || now < c.cachedNowMs {
		return c, false
	}
	ok = c.mergeCurrent(c.pending(fl, pd, now))
	return c, ok
}

// ComputeBillingSummary 只在冷启动、账期边界移动或已封口桶变化时读取整个账期。
func (m *MetricsStore) ComputeBillingSummary(h model.Host, now time.Time) model.BillingSummary {
	start, end := billingWindowUTC(h.Billing, now)
	startMs, endMs, nowMs := start.UnixMilli(), end.UnixMilli(), now.UnixMilli()
	firstMs := startMs / billingBucketMs * billingBucketMs
	bucketMs := nowMs / billingBucketMs * billingBucketMs
	empty := cachedBillingSummary{firstMs: firstMs, bucketMs: bucketMs, cachedNowMs: nowMs}
	if !model.ValidID(h.ID) {
		return empty.result(h, startMs, endMs, nowMs)
	}
	if c, ok := m.cachedBill(h.ID, firstMs, bucketMs, nowMs); ok {
		return c.result(h, startMs, endMs, nowMs)
	}

	// 与本节点提交串行，确认等待期间是否已有其他读者完成冷加载。
	lock := m.hostWriteLock(h.ID)
	lock.Lock()
	defer lock.Unlock()
	if c, ok := m.cachedBill(h.ID, firstMs, bucketMs, nowMs); ok {
		return c.result(h, startMs, endMs, nowMs)
	}
	c := empty
	m.hostBufMu.Lock()
	prev, hasPrev := m.hostCommittedPrev[h.ID]
	fl, pd := m.hostFlushingBatch[h.ID], m.hostPending[h.ID]
	m.hostBufMu.Unlock()
	var db *sql.DB
	rel := filepath.Join("hosts", h.ID, "rollup.db")
	if m.hasShard(rel) {
		entry, err := m.acquireDB(rel, "", true)
		if err != nil {
			return empty.result(h, startMs, endMs, nowMs)
		}
		defer m.releaseDB(entry)
		db = entry.db
		if !hasPrev {
			prev, err = readBillingCursor(db)
			if err != nil {
				return empty.result(h, startMs, endMs, nowMs)
			}
		}
	}
	c.lastPrev = prev
	pending := c.pending(fl, pd, nowMs)
	// 刚跨过桶边界时，未刷盘样本可能还修正上一桶。临时缓存合并结果直到本批提交。
	for key := range pending {
		if key > firstMs && key != bucketMs {
			c.includesPending = true
			break
		}
	}
	var older billingBuckets
	if c.includesPending {
		older = pending
	} else {
		c.lastPrev = prev
	}
	if err := c.load(db, older); err != nil {
		return empty.result(h, startMs, endMs, nowMs)
	}
	m.hostBufMu.Lock()
	m.billingCache[h.ID] = c
	m.hostBufMu.Unlock()
	if !c.includesPending {
		c.mergeCurrent(pending)
	}
	return c.result(h, startMs, endMs, nowMs)
}

// 三条速率序列只在重建 P95 时使用，按最长月账期限制复用容量，不驻留在每台主机的缓存中。
type billingRates [3][31 * 24 * 12]float64

var billingRatePool = sync.Pool{New: func() any { return new(billingRates) }}

func (c *cachedBillingSummary) load(db *sql.DB, pending billingBuckets) error {
	if db == nil && len(pending) == 0 {
		for i := range c.ranks {
			c.ranks[i] = rankForP95(nil)
		}
		return nil
	}
	buf := billingRatePool.Get().(*billingRates)
	defer billingRatePool.Put(buf)
	rates := [3][]float64{buf[0][:0], buf[1][:0], buf[2][:0]}
	add := func(a *billingBucketAgg) {
		if c.addEdge(a) {
			return
		}
		a.count(&c.summary)
		for i, v := range a.rates() {
			rates[i] = append(rates[i], v)
		}
	}
	if db != nil {
		rows, err := db.Query(`SELECT bucket_ms, rx_bytes, tx_bytes, covered_ms, incomplete_intervals, samples
			FROM billing_5m WHERE bucket_ms >= ? AND bucket_ms <= ?`, c.firstMs, c.bucketMs)
		if err != nil {
			return err
		}
		defer rows.Close()
		var a billingBucketAgg
		for rows.Next() {
			if err := rows.Scan(&a.bucketMs, &a.rxBytes, &a.txBytes, &a.coveredMs, &a.incomplete, &a.samples); err != nil {
				return err
			}
			a.samples = max(a.samples, 1)
			if d := pending[a.bucketMs]; d != nil {
				a.merge(d)
				delete(pending, a.bucketMs)
			}
			add(&a)
			a.parts = [5]billingCounts{}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// 明细仅按首尾两个精确主键范围读取，不扫描整月的分钟记录。
		for _, edge := range []*billingBucketAgg{&c.first, &c.current} {
			if edge.samples > 0 {
				if err := edge.loadMinutes(db); err != nil {
					return err
				}
			}
		}
	}
	for _, a := range pending {
		if a.bucketMs >= c.firstMs && a.bucketMs <= c.bucketMs {
			add(a)
		}
	}
	for i, v := range rates {
		c.ranks[i] = rankForP95(v)
	}
	return nil
}
