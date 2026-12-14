package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

// hostNetRollupBuf 保存单源主机尚未落盘的网络 5m/1h Rollup 增量桶（受 MetricsStore.netBufMu 保护，B11）。
type hostNetRollupBuf struct {
	d5          map[rollupBucketKey]*netRollupDelta
	d1h         map[rollupBucketKey]*netRollupDelta
	minLiveTs   int64
	maxRawTs    int64
	oldestWall  time.Time
	oldestNowMs int64
}

func (b *hostNetRollupBuf) entryCount() int {
	if b == nil {
		return 0
	}
	return len(b.d5) + len(b.d1h)
}

func (b *hostNetRollupBuf) hasDueBuckets(nowMs int64, nowWall time.Time) bool {
	if b == nil || b.entryCount() == 0 {
		return false
	}
	if b.entryCount() >= netRollupHostMaxEntries {
		return true
	}
	if !b.oldestWall.IsZero() && nowWall.Sub(b.oldestWall) >= netRollupMaxAge {
		return true
	}
	if b.oldestNowMs > 0 && nowMs-b.oldestNowMs >= netRollupMaxAge.Milliseconds() {
		return true
	}
	for k := range b.d5 {
		if k.bucketMs+netRollup5mMs <= nowMs {
			return true
		}
	}
	for k := range b.d1h {
		if k.bucketMs+netRollup1hMs <= nowMs {
			return true
		}
	}
	return false
}

func cloneNetRollupDelta(src *netRollupDelta) *netRollupDelta {
	if src == nil {
		return nil
	}
	cp := *src
	if len(src.hist) > 0 {
		cp.hist = make([]uint32, len(src.hist))
		copy(cp.hist, src.hist)
	}
	return &cp
}

func mergeNetRollupDeltaInto(dst, src *netRollupDelta) {
	if dst == nil || src == nil {
		return
	}
	if src.meta.targetHostID != "" {
		dst.meta.targetHostID = src.meta.targetHostID
	}
	if src.meta.targetName != "" {
		dst.meta.targetName = src.meta.targetName
	}
	if src.meta.resolvedIP != "" {
		dst.meta.resolvedIP = src.meta.resolvedIP
	}
	dst.rounds += src.rounds
	dst.unavailRounds += src.unavailRounds
	dst.sentCount += src.sentCount
	dst.successCount += src.successCount
	dst.timeoutCount += src.timeoutCount
	if src.minMs > 0 && (dst.minMs <= 0 || src.minMs < dst.minMs) {
		dst.minMs = src.minMs
	}
	if src.maxMs > dst.maxMs {
		dst.maxMs = src.maxMs
	}
	dst.meanWSum += src.meanWSum
	dst.meanWCnt += src.meanWCnt
	dst.p95Sum += src.p95Sum
	dst.p95Cnt += src.p95Cnt
	dst.stddevWSum += src.stddevWSum
	if src.lastTsMs >= dst.lastTsMs {
		dst.lastTsMs = src.lastTsMs
		if src.lastStatus != "" {
			dst.lastStatus = src.lastStatus
		}
	} else if dst.lastStatus == "" && src.lastStatus != "" {
		dst.lastStatus = src.lastStatus
	}
	if len(src.hist) > 0 {
		dst.hist = model.MergeHistBuckets(dst.hist, src.hist)
	}
}

func (b *hostNetRollupBuf) mergeFrom(src *hostNetRollupBuf, nowMs int64, nowWall time.Time) int {
	if src == nil || src.entryCount() == 0 {
		return 0
	}
	wasEmpty := b.entryCount() == 0
	if b.d5 == nil && len(src.d5) > 0 {
		b.d5 = make(map[rollupBucketKey]*netRollupDelta, len(src.d5))
	}
	if b.d1h == nil && len(src.d1h) > 0 {
		b.d1h = make(map[rollupBucketKey]*netRollupDelta, len(src.d1h))
	}
	added := 0
	for k, d := range src.d5 {
		if cur, ok := b.d5[k]; ok {
			mergeNetRollupDeltaInto(cur, d)
		} else {
			b.d5[k] = cloneNetRollupDelta(d)
			added++
		}
	}
	for k, d := range src.d1h {
		if cur, ok := b.d1h[k]; ok {
			mergeNetRollupDeltaInto(cur, d)
		} else {
			b.d1h[k] = cloneNetRollupDelta(d)
			added++
		}
	}
	if src.minLiveTs > 0 && (b.minLiveTs == 0 || src.minLiveTs < b.minLiveTs) {
		b.minLiveTs = src.minLiveTs
	}
	if src.maxRawTs > b.maxRawTs {
		b.maxRawTs = src.maxRawTs
	}
	if wasEmpty {
		if !src.oldestWall.IsZero() {
			b.oldestWall = src.oldestWall
		} else {
			b.oldestWall = nowWall
		}
		if src.oldestNowMs > 0 {
			b.oldestNowMs = src.oldestNowMs
		} else {
			b.oldestNowMs = nowMs
		}
	} else {
		if !src.oldestWall.IsZero() && (b.oldestWall.IsZero() || src.oldestWall.Before(b.oldestWall)) {
			b.oldestWall = src.oldestWall
		}
		if src.oldestNowMs > 0 && (b.oldestNowMs == 0 || src.oldestNowMs < b.oldestNowMs) {
			b.oldestNowMs = src.oldestNowMs
		}
	}
	return added
}

func (b *hostNetRollupBuf) splitDue(forceAll, globalOver bool, nowMs int64, nowWall time.Time) (due *hostNetRollupBuf, removed int, wm5, wm1h int64) {
	if b == nil || b.entryCount() == 0 {
		return nil, 0, 0, 0
	}
	flushWhole := forceAll || globalOver ||
		b.entryCount() >= netRollupHostMaxEntries ||
		(!b.oldestWall.IsZero() && nowWall.Sub(b.oldestWall) >= netRollupMaxAge) ||
		(b.oldestNowMs > 0 && nowMs-b.oldestNowMs >= netRollupMaxAge.Milliseconds())
	if flushWhole {
		due = &hostNetRollupBuf{
			d5:          b.d5,
			d1h:         b.d1h,
			minLiveTs:   b.minLiveTs,
			maxRawTs:    b.maxRawTs,
			oldestWall:  b.oldestWall,
			oldestNowMs: b.oldestNowMs,
		}
		removed = len(b.d5) + len(b.d1h)
		b.d5 = nil
		b.d1h = nil
		b.oldestWall = time.Time{}
		b.oldestNowMs = 0
		return due, removed, due.maxRawTs, due.maxRawTs
	}

	var due5, due1h map[rollupBucketKey]*netRollupDelta
	var minRem5, minRem1h int64
	for k, d := range b.d5 {
		if k.bucketMs+netRollup5mMs <= nowMs {
			if due5 == nil {
				due5 = make(map[rollupBucketKey]*netRollupDelta)
			}
			due5[k] = d
			delete(b.d5, k)
			removed++
		} else if minRem5 == 0 || k.bucketMs < minRem5 {
			minRem5 = k.bucketMs
		}
	}
	for k, d := range b.d1h {
		if k.bucketMs+netRollup1hMs <= nowMs {
			if due1h == nil {
				due1h = make(map[rollupBucketKey]*netRollupDelta)
			}
			due1h[k] = d
			delete(b.d1h, k)
			removed++
		} else if minRem1h == 0 || k.bucketMs < minRem1h {
			minRem1h = k.bucketMs
		}
	}
	if removed == 0 {
		return nil, 0, 0, 0
	}
	due = &hostNetRollupBuf{
		d5:          due5,
		d1h:         due1h,
		minLiveTs:   b.minLiveTs,
		maxRawTs:    b.maxRawTs,
		oldestWall:  b.oldestWall,
		oldestNowMs: b.oldestNowMs,
	}
	if len(b.d5) == 0 {
		wm5 = b.maxRawTs
	} else if minRem5 > 0 {
		wm5 = minRem5 - 1
	}
	if len(b.d1h) == 0 {
		wm1h = b.maxRawTs
	} else if minRem1h > 0 {
		wm1h = minRem1h - 1
	}
	if b.entryCount() == 0 {
		b.oldestWall = time.Time{}
		b.oldestNowMs = 0
	} else {
		b.oldestWall = nowWall
		b.oldestNowMs = nowMs
	}
	return due, removed, wm5, wm1h
}

func buildNetRollupBufFromSamples(batch []model.NetProbeSample, minLiveTs int64) *hostNetRollupBuf {
	if len(batch) == 0 {
		return nil
	}
	buf := &hostNetRollupBuf{
		d5:        make(map[rollupBucketKey]*netRollupDelta, len(batch)),
		d1h:       make(map[rollupBucketKey]*netRollupDelta, len(batch)),
		minLiveTs: minLiveTs,
	}
	for i := range batch {
		buf.addSample(batch[i])
	}
	return buf
}

func (buf *hostNetRollupBuf) addSample(s model.NetProbeSample) {
	if s.TimestampMs > buf.maxRawTs {
		buf.maxRawTs = s.TimestampMs
	}
	if buf.minLiveTs == 0 || s.TimestampMs < buf.minLiveTs {
		buf.minLiveTs = s.TimestampMs
	}
	hist := extractSampleHist(&s)
	tk := netTargetKey{
		targetID:    s.TargetID,
		protocol:    string(s.Protocol),
		family:      s.Family,
		routeMode:   string(s.RouteMode),
		relayHostID: s.RelayHostID,
	}
	b5 := (s.TimestampMs / netRollup5mMs) * netRollup5mMs
	k5 := rollupBucketKey{netTargetKey: tk, bucketMs: b5}
	d5 := buf.d5[k5]
	if d5 == nil {
		d5 = &netRollupDelta{meta: netDictMeta{netTargetKey: tk}, bucketMs: b5}
		buf.d5[k5] = d5
	}
	d5.addSample(s, hist)

	b1h := (s.TimestampMs / netRollup1hMs) * netRollup1hMs
	k1h := rollupBucketKey{netTargetKey: tk, bucketMs: b1h}
	d1h := buf.d1h[k1h]
	if d1h == nil {
		d1h = &netRollupDelta{meta: netDictMeta{netTargetKey: tk}, bucketMs: b1h}
		buf.d1h[k1h] = d1h
	}
	d1h.addSample(s, hist)
}

func advanceRollupWatermarkTx(tx *sql.Tx, key string, wm int64) error {
	if wm <= 0 {
		return nil
	}
	cur, err := readNetMetaInt(tx, key)
	if err != nil {
		return err
	}
	if wm <= cur {
		return nil
	}
	return requireOneRow(tx.Exec(`INSERT OR REPLACE INTO net_rollup_meta(key,val) VALUES(?,?)`, key, strconv.FormatInt(wm, 10)))
}

// 冷打开时由 acquireDB 初始化；若之前只读路径已缓存了空库或旧版句柄，
// 仍需在首次恢复/写入前显式建表。调用方持有对应主机的 netWriteLock。
func (m *MetricsStore) acquireNetRollupForWrite(rel string) (*dbEntry, error) {
	entry, err := m.acquireDB(rel, netRollupDDL, false)
	if err != nil {
		return nil, err
	}
	if !entry.netRollupSchema {
		if _, err := entry.db.Exec(netRollupDDL); err != nil {
			m.releaseDB(entry)
			return nil, err
		}
		entry.netRollupSchema = true
	}
	return entry, nil
}

func (m *MetricsStore) writeNetRollupDeltasToDB(sourceHostID string, due *hostNetRollupBuf, wm5, wm1h int64) error {
	if due == nil || due.entryCount() == 0 {
		return nil
	}
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	isNewRollup := !m.hasShard(rel)
	entry, err := m.acquireNetRollupForWrite(rel)
	if err != nil {
		return err
	}
	defer m.releaseDB(entry)

	tx, err := entry.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	wroteLiveSince := false
	if due.minLiveTs > 0 {
		if _, exists := m.netRollupLiveSinceSet.Load(rel); !exists {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO net_rollup_meta(key, val) VALUES ('live_since_ms', ?)`, strconv.FormatInt(due.minLiveTs, 10)); err != nil {
				return err
			}
			wroteLiveSince = true
		}
	}
	wroteInitDone := false
	if isNewRollup && !m.hasUnbackfilledRawBefore(sourceHostID, due.minLiveTs) {
		if err := markNetRollupReady(tx); err != nil {
			return err
		}
		wroteInitDone = true
	}

	dc := newTxDictCache(entry)
	defer dc.close()
	if len(due.d5) > 0 {
		if err := applyNetRollupDeltas(tx, dc, "net_rollup_5m", due.d5); err != nil {
			return err
		}
	}
	if len(due.d1h) > 0 {
		if err := applyNetRollupDeltas(tx, dc, "net_rollup_1h", due.d1h); err != nil {
			return err
		}
	}
	if err := advanceRollupWatermarkTx(tx, "rollup_5m_watermark_ms", wm5); err != nil {
		return err
	}
	if err := advanceRollupWatermarkTx(tx, "rollup_1h_watermark_ms", wm1h); err != nil {
		return err
	}
	dc.close()
	if err := tx.Commit(); err != nil {
		return err
	}
	dc.commit(entry)
	if wroteLiveSince {
		m.netRollupLiveSinceSet.Store(rel, struct{}{})
	}
	if wroteInitDone {
		m.netRollupReadyCache.Store(rel, struct{}{})
	}
	m.netRollupRecoveredCache.Store(sourceHostID, struct{}{})
	m.netFlushTxCount.Add(1)
	return nil
}

// replaceNetRollupDeltas 用于崩溃水位恢复：按精确桶覆盖写入而非叠加，彻底杜绝重启重复累加（B11）。
func replaceNetRollupDeltas(tx *sql.Tx, dc *txDictCache, table string, deltas map[rollupBucketKey]*netRollupDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	type orderedDelta struct {
		tid int64
		d   *netRollupDelta
	}
	ordered := make([]orderedDelta, 0, len(deltas))
	for _, d := range deltas {
		tid, err := dc.upsert(tx, d.meta)
		if err != nil {
			return err
		}
		ordered = append(ordered, orderedDelta{tid: tid, d: d})
	}
	if len(ordered) > 1 {
		sort.Slice(ordered, func(i, j int) bool {
			if ordered[i].tid != ordered[j].tid {
				return ordered[i].tid < ordered[j].tid
			}
			return ordered[i].d.bucketMs < ordered[j].d.bucketMs
		})
	}
	upStmt, err := tx.Prepare(`INSERT INTO ` + table + `(
		tid, bucket_ms, rounds, unavail_rounds, sent_count, success_count, timeout_count,
		min_ms, mean_w_sum, mean_w_cnt, max_ms, p95_sum, p95_cnt, stddev_w_sum, last_status, hist_blob
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(tid, bucket_ms) DO UPDATE SET
		rounds = excluded.rounds,
		unavail_rounds = excluded.unavail_rounds,
		sent_count = excluded.sent_count,
		success_count = excluded.success_count,
		timeout_count = excluded.timeout_count,
		min_ms = excluded.min_ms,
		mean_w_sum = excluded.mean_w_sum,
		mean_w_cnt = excluded.mean_w_cnt,
		max_ms = excluded.max_ms,
		p95_sum = excluded.p95_sum,
		p95_cnt = excluded.p95_cnt,
		stddev_w_sum = excluded.stddev_w_sum,
		last_status = excluded.last_status,
		hist_blob = excluded.hist_blob`)
	if err != nil {
		return err
	}
	defer upStmt.Close()
	for _, item := range ordered {
		d := item.d
		lastStatus := d.lastStatus
		if lastStatus == "" {
			if d.unavailRounds == d.rounds && d.rounds > 0 {
				lastStatus = "icmp_unavailable"
			} else if d.sentCount > 0 && d.successCount == 0 {
				lastStatus = "timeout"
			} else {
				lastStatus = "ok"
			}
		}
		if err := requireOneRow(upStmt.Exec(
			item.tid, d.bucketMs, d.rounds, d.unavailRounds, d.sentCount, d.successCount, d.timeoutCount,
			d.minMs, d.meanWSum, d.meanWCnt, d.maxMs, d.p95Sum, d.p95Cnt, d.stddevWSum,
			encodeNetStatus(lastStatus), model.EncodeHistBuckets(d.hist),
		)); err != nil {
			return err
		}
	}
	return nil
}

type netMetaReader interface {
	QueryRow(string, ...any) *sql.Row
}

func readNetMetaInt(db netMetaReader, key string) (int64, error) {
	var raw string
	err := db.QueryRow(`SELECT val FROM net_rollup_meta WHERE key=?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(raw, 10, 64)
}

func (m *MetricsStore) ensureNetRollupRecovered(source string) error {
	if _, ok := m.netRollupRecoveredCache.Load(source); ok {
		return nil
	}
	lock := m.netWriteLock(source)
	lock.Lock()
	defer lock.Unlock()
	return m.ensureNetRollupRecoveredLocked(source)
}

// 首次写入必须先核对重启前的原始行，避免将本批新写入的行同时作为恢复量和实时增量计入。
func (m *MetricsStore) ensureNetRollupRecoveredLocked(source string) error {
	if _, ok := m.netRollupRecoveredCache.Load(source); ok {
		return nil
	}
	dir := filepath.Join("network", source)
	rel := filepath.Join(dir, "rollup.db")
	if !m.hasShard(rel) {
		if _, err := os.Stat(filepath.Join(m.baseDir, rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		m.netRollupRecoveredCache.Store(source, struct{}{})
		return nil
	}
	entry, err := m.acquireNetRollupForWrite(rel)
	if err != nil {
		return err
	}
	defer m.releaseDB(entry)
	wm5, err := readNetMetaInt(entry.db, "rollup_5m_watermark_ms")
	if err != nil {
		return err
	}
	wm1, err := readNetMetaInt(entry.db, "rollup_1h_watermark_ms")
	if err != nil {
		return err
	}
	if wm5 <= 0 && wm1 <= 0 {
		m.netRollupRecoveredCache.Store(source, struct{}{})
		return nil
	}
	live, err := readNetMetaInt(entry.db, "live_since_ms")
	if err != nil {
		return err
	}
	// 5m 和 1h 可分别封口，缺少其中一层的水位时从第一条实时样本开始核对。
	if wm5 <= 0 {
		wm5 = max(0, live-1)
	}
	if wm1 <= 0 {
		wm1 = max(0, live-1)
	}
	start := min(wm5, wm1)
	firstDay := time.UnixMilli(start).UTC().Format("20060102")
	files, err := os.ReadDir(filepath.Join(m.baseDir, dir))
	if err != nil {
		return err
	}
	for _, file := range files {
		if !strings.HasPrefix(file.Name(), "raw_") || !strings.HasSuffix(file.Name(), ".db") {
			continue
		}
		day := strings.TrimSuffix(strings.TrimPrefix(file.Name(), "raw_"), ".db")
		if day < firstDay {
			continue
		}
		raw := filepath.Join(dir, file.Name())
		hasNew, err := m.hasNetRawAfter(raw, start)
		if err != nil {
			return err
		}
		if !hasNew {
			continue
		}
		var done bool
		if err := entry.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM net_rollup_backfill WHERE day=?)`, day).Scan(&done); err != nil {
			return err
		}
		from := start / netRollup1hMs * netRollup1hMs
		if !done {
			from = max(from, live)
		}
		buf := hostNetRollupBuf{d5: make(map[rollupBucketKey]*netRollupDelta), d1h: make(map[rollupBucketKey]*netRollupDelta)}
		if err := m.scanNetRawRange(context.Background(), raw, from, buf.addSample); err != nil {
			return err
		}
		// 只覆盖含水位之后原始行的键，但每个键都从完整桶开始扫描。
		for key, d := range buf.d5 {
			if d.lastTsMs <= wm5 {
				delete(buf.d5, key)
			}
		}
		for key, d := range buf.d1h {
			if d.lastTsMs <= wm1 {
				delete(buf.d1h, key)
			}
		}
		if buf.entryCount() == 0 {
			continue
		}
		if err := m.commitRecoveredNetDay(source, entry, &buf); err != nil {
			return err
		}
	}
	m.netRollupRecoveredCache.Store(source, struct{}{})
	return nil
}

func (m *MetricsStore) commitRecoveredNetDay(source string, entry *dbEntry, buf *hostNetRollupBuf) error {
	tx, err := entry.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	dc := newTxDictCache(entry)
	defer dc.close()
	if err := replaceNetRollupDeltas(tx, dc, "net_rollup_5m", buf.d5); err != nil {
		return err
	}
	if err := replaceNetRollupDeltas(tx, dc, "net_rollup_1h", buf.d1h); err != nil {
		return err
	}
	if err := advanceRollupWatermarkTx(tx, "rollup_5m_watermark_ms", buf.maxRawTs); err != nil {
		return err
	}
	if err := advanceRollupWatermarkTx(tx, "rollup_1h_watermark_ms", buf.maxRawTs); err != nil {
		return err
	}
	dc.close()
	if err := tx.Commit(); err != nil {
		return err
	}
	dc.commit(entry)
	m.netBufMu.Lock()
	m.netRollupCommitGen[source]++
	m.netBufMu.Unlock()
	return nil
}

func (m *MetricsStore) hasNetRawBefore(rel string, ts int64) (bool, error) {
	return m.hasNetRawOnSide(rel, ts, "<")
}

func (m *MetricsStore) hasNetRawAfter(rel string, ts int64) (bool, error) {
	return m.hasNetRawOnSide(rel, ts, ">")
}

func (m *MetricsStore) hasNetRawOnSide(rel string, ts int64, op string) (bool, error) {
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return false, err
	}
	defer m.releaseDB(entry)
	var found bool
	switch detectNetRawSchema(entry) {
	case netSchemaV2:
		err = entry.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM net_target_dict d CROSS JOIN net_raw_v2 r
			ON r.tid=d.tid WHERE r.ts_ms `+op+` ? AND d.target_id NOT GLOB 'diag_*')`, ts).Scan(&found)
	case netSchemaV1:
		err = entry.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM net_raw WHERE ts_ms `+op+` ? AND target_id NOT GLOB 'diag_*')`, ts).Scan(&found)
	default:
		return false, fmt.Errorf("unknown network shard schema: %s", rel)
	}
	return found, err
}

func (m *MetricsStore) scanNetRawRange(ctx context.Context, rel string, fromTsMs int64, fn func(model.NetProbeSample)) error {
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return err
	}
	defer m.releaseDB(entry)
	switch detectNetRawSchema(entry) {
	case netSchemaV2:
		rows, err := entry.db.QueryContext(ctx, `SELECT r.ts_ms, d.target_id, d.target_host_id, d.target_name, d.protocol, d.family, d.route_mode, d.relay_host_id, d.resolved_ip,
			r.sent_count, r.success_count, r.timeout_count, r.status_code, r.min_ms, r.mean_ms, r.max_ms, r.p95_ms, r.stddev_ms, r.raw_blob, r.hist_blob
			FROM net_raw_v2 r LEFT JOIN net_target_dict d ON r.tid=d.tid
			WHERE r.ts_ms >= ? AND (d.tid IS NULL OR d.target_id NOT GLOB 'diag_*')`, fromTsMs)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s model.NetProbeSample
			var proto, rm string
			var rawStatus any
			var histBlob []byte
			if err := rows.Scan(
				&s.TimestampMs, &s.TargetID, &s.TargetHost, &s.TargetName, &proto, &s.Family, &rm, &s.RelayHostID, &s.ResolvedIP,
				&s.SentCount, &s.SuccessCount, &s.TimeoutCount, &rawStatus, &s.MinMs, &s.MeanMs, &s.MaxMs, &s.P95Ms, &s.StdDevMs, &s.RawSamplesBlob, &histBlob,
			); err != nil {
				return err
			}
			s.Protocol = model.ProbeProtocol(proto)
			s.RouteMode = model.ProbeRouteMode(rm)
			s.StatusCode = decodeNetStatus(rawStatus)
			if len(histBlob) > 0 {
				s.HistBuckets = model.DecodeHistBuckets(histBlob)
				if len(s.HistBuckets) == 0 {
					return fmt.Errorf("invalid network histogram in %s at %d", rel, s.TimestampMs)
				}
			}
			fn(s)
		}
		return rows.Err()
	case netSchemaV1:
		rows, err := entry.db.QueryContext(ctx, `SELECT ts_ms, target_id, COALESCE(target_host_id,''), target_name, protocol, family, route_mode, COALESCE(relay_host_id,''), COALESCE(resolved_ip,''),
			COALESCE(sent_count,0), COALESCE(success_count,0), COALESCE(timeout_count,0), COALESCE(status_code,''), COALESCE(min_ms,0), COALESCE(mean_ms,0), COALESCE(max_ms,0), COALESCE(p95_ms,0), COALESCE(stddev_ms,0), raw_blob, COALESCE(hist_json,'')
			FROM net_raw WHERE ts_ms >= ? AND target_id NOT GLOB 'diag_*'`, fromTsMs)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s model.NetProbeSample
			var proto, rm, hj string
			if err := rows.Scan(
				&s.TimestampMs, &s.TargetID, &s.TargetHost, &s.TargetName, &proto, &s.Family, &rm, &s.RelayHostID, &s.ResolvedIP,
				&s.SentCount, &s.SuccessCount, &s.TimeoutCount, &s.StatusCode, &s.MinMs, &s.MeanMs, &s.MaxMs, &s.P95Ms, &s.StdDevMs, &s.RawSamplesBlob, &hj,
			); err != nil {
				return err
			}
			s.Protocol = model.ProbeProtocol(proto)
			s.RouteMode = model.ProbeRouteMode(rm)
			if hj != "" {
				if err := json.Unmarshal([]byte(hj), &s.HistBuckets); err != nil {
					return err
				}
			}
			fn(s)
		}
		return rows.Err()
	}
	return fmt.Errorf("unknown network shard schema: %s", rel)
}

// --- B9/B11 无 flush 内存合并读辅助 ---

type netRawSampleKey struct {
	targetID    string
	protocol    string
	family      string
	routeMode   string
	relayHostID string
	tsMs        int64
}

func makeNetRawSampleKey(s model.NetProbeSample) netRawSampleKey {
	return netRawSampleKey{
		targetID:    s.TargetID,
		protocol:    string(s.Protocol),
		family:      s.Family,
		routeMode:   string(s.RouteMode),
		relayHostID: s.RelayHostID,
		tsMs:        s.TimestampMs,
	}
}

func makeTargetIDFilter(targetID string, targetIDs []string) (string, map[string]struct{}) {
	if targetID != "" {
		return targetID, nil
	}
	if len(targetIDs) == 1 {
		return targetIDs[0], nil
	}
	if len(targetIDs) > 1 {
		set := make(map[string]struct{}, len(targetIDs))
		for _, id := range targetIDs {
			set[id] = struct{}{}
		}
		return "", set
	}
	return "", nil
}

func matchesNetKeyFilter(k netTargetKey, singleTarget string, targetSet map[string]struct{}, protocol, family, routeMode string, excludeDiagAndRelay bool) bool {
	if excludeDiagAndRelay {
		if strings.HasPrefix(k.targetID, "diag_") || k.routeMode == "relay" || k.relayHostID != "" {
			return false
		}
	}
	if singleTarget != "" && k.targetID != singleTarget {
		return false
	}
	if targetSet != nil {
		if _, ok := targetSet[k.targetID]; !ok {
			return false
		}
	}
	if protocol != "" && k.protocol != protocol {
		return false
	}
	if family != "" && k.family != family {
		return false
	}
	if routeMode != "" && k.routeMode != routeMode {
		return false
	}
	return true
}

func matchesNetSampleFilter(s model.NetProbeSample, singleTarget string, targetSet map[string]struct{}, protocol, family, routeMode string, excludeDiagAndRelay bool) bool {
	return matchesNetKeyFilter(netTargetKey{
		targetID:    s.TargetID,
		protocol:    string(s.Protocol),
		family:      s.Family,
		routeMode:   string(s.RouteMode),
		relayHostID: s.RelayHostID,
	}, singleTarget, targetSet, protocol, family, routeMode, excludeDiagAndRelay)
}

func hydrateMemNetSample(sourceHostID string, s model.NetProbeSample) model.NetProbeSample {
	s.SourceID = sourceHostID
	if len(s.RawSamplesBlob) > 0 {
		s.RawSamplesMs = model.DecodeRawSamplesMs(s.RawSamplesBlob)
	}
	if len(s.HistBuckets) > 0 {
		cp := make([]uint32, len(s.HistBuckets))
		copy(cp, s.HistBuckets)
		s.HistBuckets = cp
	} else if len(s.RawSamplesMs) > 0 {
		s.HistBuckets = model.BuildHistBuckets(s.RawSamplesMs)
	}
	s.P50Ms = model.ComputeSampleP50(&s)
	return s
}

func (m *MetricsStore) snapshotNetRawFiltered(
	sourceHostID, targetID string,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
) (sorted []model.NetProbeSample, byKey map[netRawSampleKey]model.NetProbeSample, days map[string]struct{}, minTs, maxTs int64) {
	m.netBufMu.Lock()
	rawFl := m.netFlushingBatch[sourceHostID]
	rawPd := m.netPending[sourceHostID]
	if len(rawFl) == 0 && len(rawPd) == 0 {
		m.netBufMu.Unlock()
		return nil, nil, nil, 0, 0
	}
	var fl, pd []model.NetProbeSample
	if len(rawFl) > 0 {
		fl = make([]model.NetProbeSample, len(rawFl))
		copy(fl, rawFl)
	}
	if len(rawPd) > 0 {
		pd = make([]model.NetProbeSample, len(rawPd))
		copy(pd, rawPd)
	}
	m.netBufMu.Unlock()

	singleTarget, targetSet := makeTargetIDFilter(targetID, targetIDs)
	addBatch := func(batch []model.NetProbeSample) {
		for _, s := range batch {
			if s.TimestampMs < fromMs || s.TimestampMs > toMs {
				continue
			}
			if !matchesNetSampleFilter(s, singleTarget, targetSet, protocol, family, routeMode, excludeDiagAndRelay) {
				continue
			}
			if byKey == nil {
				byKey = make(map[netRawSampleKey]model.NetProbeSample, len(batch))
				days = make(map[string]struct{}, 2)
				minTs = s.TimestampMs
				maxTs = s.TimestampMs
			} else {
				if s.TimestampMs < minTs {
					minTs = s.TimestampMs
				}
				if s.TimestampMs > maxTs {
					maxTs = s.TimestampMs
				}
			}
			byKey[makeNetRawSampleKey(s)] = s
			days[time.UnixMilli(s.TimestampMs).UTC().Format("20060102")] = struct{}{}
		}
	}
	addBatch(fl)
	addBatch(pd)
	if len(byKey) == 0 {
		return nil, nil, nil, 0, 0
	}
	sorted = make([]model.NetProbeSample, 0, len(byKey))
	for _, s := range byKey {
		sorted = append(sorted, s)
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].TimestampMs != sorted[j].TimestampMs {
			return sorted[i].TimestampMs < sorted[j].TimestampMs
		}
		if sorted[i].TargetID != sorted[j].TargetID {
			return sorted[i].TargetID < sorted[j].TargetID
		}
		if sorted[i].Protocol != sorted[j].Protocol {
			return sorted[i].Protocol < sorted[j].Protocol
		}
		if sorted[i].Family != sorted[j].Family {
			return sorted[i].Family < sorted[j].Family
		}
		if sorted[i].RouteMode != sorted[j].RouteMode {
			return sorted[i].RouteMode < sorted[j].RouteMode
		}
		return sorted[i].RelayHostID < sorted[j].RelayHostID
	})
	return sorted, byKey, days, minTs, maxTs
}

func (m *MetricsStore) netCommitGen(sourceHostID string) uint64 {
	m.netBufMu.Lock()
	gen := m.netRollupCommitGen[sourceHostID]
	m.netBufMu.Unlock()
	return gen
}

func (m *MetricsStore) hasUnflushedNetRollupMem(sourceHostID string) (bool, int64) {
	m.netBufMu.Lock()
	defer m.netBufMu.Unlock()
	var minTs int64
	found := false
	checkTs := func(ts int64) {
		if ts > 0 && (!found || ts < minTs) {
			minTs = ts
			found = true
		}
	}
	if rb := m.netRollupFlushing[sourceHostID]; rb != nil && rb.entryCount() > 0 {
		checkTs(rb.minLiveTs)
	}
	if rb := m.netRollupPending[sourceHostID]; rb != nil && rb.entryCount() > 0 {
		checkTs(rb.minLiveTs)
	}
	for _, s := range m.netFlushingBatch[sourceHostID] {
		if !strings.HasPrefix(s.TargetID, "diag_") {
			checkTs(s.TimestampMs)
		}
	}
	for _, s := range m.netPending[sourceHostID] {
		if !strings.HasPrefix(s.TargetID, "diag_") {
			checkTs(s.TimestampMs)
		}
	}
	return found, minTs
}

func (m *MetricsStore) snapshotNetRollupDeltas(
	sourceHostID, table, targetID string,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
) (uint64, bool, map[rollupBucketKey]*netRollupDelta) {
	bucketSz := rollupBucketSizeMs(table)
	alignedFrom := alignRollupFromMs(fromMs, table)
	singleTarget, targetSet := makeTargetIDFilter(targetID, targetIDs)

	m.netBufMu.Lock()
	gen := m.netRollupCommitGen[sourceHostID]
	rFl := m.netRollupFlushing[sourceHostID]
	rPd := m.netRollupPending[sourceHostID]
	rawFlSrc := m.netFlushingBatch[sourceHostID]
	rawPdSrc := m.netPending[sourceHostID]
	if rFl.entryCount() == 0 && rPd.entryCount() == 0 && len(rawFlSrc) == 0 && len(rawPdSrc) == 0 {
		m.netBufMu.Unlock()
		return gen, false, nil
	}
	var deltas map[rollupBucketKey]*netRollupDelta
	pickMap := func(src map[rollupBucketKey]*netRollupDelta) {
		for k, d := range src {
			if k.bucketMs < alignedFrom || k.bucketMs > toMs {
				continue
			}
			if strings.HasPrefix(k.targetID, "diag_") {
				continue
			}
			if !matchesNetKeyFilter(k.netTargetKey, singleTarget, targetSet, protocol, family, routeMode, excludeDiagAndRelay) {
				continue
			}
			if deltas == nil {
				deltas = make(map[rollupBucketKey]*netRollupDelta, 8)
			}
			if cur, ok := deltas[k]; ok {
				mergeNetRollupDeltaInto(cur, d)
			} else {
				deltas[k] = cloneNetRollupDelta(d)
			}
		}
	}
	if rFl != nil {
		if table == "net_rollup_1h" {
			pickMap(rFl.d1h)
		} else {
			pickMap(rFl.d5)
		}
	}
	if rPd != nil {
		if table == "net_rollup_1h" {
			pickMap(rPd.d1h)
		} else {
			pickMap(rPd.d5)
		}
	}
	var rawFl, rawPd []model.NetProbeSample
	if len(rawFlSrc) > 0 {
		rawFl = make([]model.NetProbeSample, len(rawFlSrc))
		copy(rawFl, rawFlSrc)
	}
	if len(rawPdSrc) > 0 {
		rawPd = make([]model.NetProbeSample, len(rawPdSrc))
		copy(rawPd, rawPdSrc)
	}
	m.netBufMu.Unlock()

	// 在锁外做直方图提取与分桶累加，避免长时间占用 netBufMu
	addRaw := func(batch []model.NetProbeSample) {
		for i := range batch {
			s := batch[i]
			if strings.HasPrefix(s.TargetID, "diag_") {
				continue
			}
			bms := (s.TimestampMs / bucketSz) * bucketSz
			if bms < alignedFrom || bms > toMs {
				continue
			}
			tk := netTargetKey{
				targetID:    s.TargetID,
				protocol:    string(s.Protocol),
				family:      s.Family,
				routeMode:   string(s.RouteMode),
				relayHostID: s.RelayHostID,
			}
			if !matchesNetKeyFilter(tk, singleTarget, targetSet, protocol, family, routeMode, excludeDiagAndRelay) {
				continue
			}
			if deltas == nil {
				deltas = make(map[rollupBucketKey]*netRollupDelta, 8)
			}
			k := rollupBucketKey{netTargetKey: tk, bucketMs: bms}
			d := deltas[k]
			if d == nil {
				d = &netRollupDelta{meta: netDictMeta{netTargetKey: tk}, bucketMs: bms}
				deltas[k] = d
			}
			d.addSample(s, extractSampleHist(&s))
		}
	}
	addRaw(rawFl)
	addRaw(rawPd)
	return gen, true, deltas
}

func makeDeltaFromDiskRollup(
	bucketMs int64,
	targetID, targetHost, targetName, proto, family, routeMode, relayHostID, resolvedIP string,
	rounds, unavail, sent, succ, timeout int,
	minMs, meanWSum float64, meanWCnt int, maxMs, p95Sum float64, p95Cnt int, stdWSum float64,
	rawStatus any, histBlob []byte,
) netRollupDelta {
	d := netRollupDelta{
		meta: netDictMeta{
			netTargetKey: netTargetKey{
				targetID:    targetID,
				protocol:    proto,
				family:      family,
				routeMode:   routeMode,
				relayHostID: relayHostID,
			},
			targetHostID: targetHost,
			targetName:   targetName,
			resolvedIP:   resolvedIP,
		},
		bucketMs:      bucketMs,
		rounds:        rounds,
		unavailRounds: unavail,
		sentCount:     sent,
		successCount:  succ,
		timeoutCount:  timeout,
		minMs:         minMs,
		meanWSum:      meanWSum,
		meanWCnt:      meanWCnt,
		maxMs:         maxMs,
		p95Sum:        p95Sum,
		p95Cnt:        p95Cnt,
		stddevWSum:    stdWSum,
		lastStatus:    decodeNetStatus(rawStatus),
	}
	if len(histBlob) > 0 {
		d.hist = model.DecodeHistBuckets(histBlob)
	}
	return d
}

func resolvedDeltaStatus(d *netRollupDelta) string {
	if d.rounds > 0 && d.unavailRounds >= d.rounds {
		return "icmp_unavailable"
	}
	if d.lastStatus != "" {
		return d.lastStatus
	}
	if d.sentCount > 0 && d.successCount == 0 {
		return "timeout"
	}
	return "ok"
}

func buildDeferredFromRollupDelta(sourceHostID string, d *netRollupDelta) deferredNetSample {
	var histBlob []byte
	if len(d.hist) > 0 {
		histBlob = model.EncodeHistBuckets(d.hist)
	}
	return buildDeferredRollupSample(
		sourceHostID, d.bucketMs,
		d.meta.targetID, d.meta.targetHostID, d.meta.targetName,
		d.meta.protocol, d.meta.family, d.meta.routeMode, d.meta.relayHostID, d.meta.resolvedIP,
		d.rounds, d.unavailRounds, d.sentCount, d.successCount, d.timeoutCount,
		d.minMs, d.meanWSum, d.meanWCnt, d.maxMs, d.p95Sum, d.p95Cnt, d.stddevWSum,
		resolvedDeltaStatus(d), histBlob,
	)
}

func buildRollup5mBucketFromDelta(d *netRollupDelta) (NetRollup5mBucket, bool) {
	if d.rounds <= 0 || d.unavailRounds >= d.rounds {
		return NetRollup5mBucket{}, false
	}
	b := NetRollup5mBucket{
		BucketMs:     d.bucketMs,
		TargetID:     d.meta.targetID,
		Protocol:     model.ProbeProtocol(d.meta.protocol),
		Family:       d.meta.family,
		RouteMode:    model.ProbeRouteMode(d.meta.routeMode),
		RelayHostID:  d.meta.relayHostID,
		Rounds:       d.rounds - d.unavailRounds,
		SentCount:    d.sentCount,
		SuccessCount: d.successCount,
		StatusCode:   resolvedDeltaStatus(d),
		MinMs:        d.minMs,
		MaxMs:        d.maxMs,
	}
	if d.sentCount > 0 {
		lost := d.sentCount - d.successCount
		if lost < 0 {
			lost = 0
		}
		b.LossPct = float64(lost) * 100.0 / float64(d.sentCount)
	}
	if d.meanWCnt > 0 {
		b.MeanMs = d.meanWSum / float64(d.meanWCnt)
		if d.stddevWSum > 0 {
			b.StdDevMs = d.stddevWSum / float64(d.meanWCnt)
		}
	}
	if len(d.hist) > 0 && d.successCount > 0 {
		b.P50Ms = model.QuantileFromHistClamped(d.hist, 0.50, d.minMs, d.maxMs)
		b.P95Ms = model.QuantileFromHistClamped(d.hist, 0.95, d.minMs, d.maxMs)
	} else {
		b.P50Ms = b.MeanMs
		if d.p95Cnt > 0 {
			b.P95Ms = d.p95Sum / float64(d.p95Cnt)
		} else {
			b.P95Ms = b.MeanMs
		}
	}
	if b.P50Ms <= 0 && b.MeanMs > 0 {
		b.P50Ms = b.MeanMs
	}
	if b.MaxMs > 0 && b.P95Ms > b.MaxMs {
		b.P95Ms = b.MaxMs
	}
	if b.P95Ms > 0 && b.P50Ms > b.P95Ms {
		b.P50Ms = b.P95Ms
	}
	return b, true
}

func buildAggRowFromRollupDelta(sourceHostID string, d *netRollupDelta) NetProbeAggRow {
	var histBlob []byte
	if len(d.hist) > 0 {
		histBlob = model.EncodeHistBuckets(d.hist)
	}
	s := buildNetSampleFromRollupOpts(
		sourceHostID, d.bucketMs,
		d.meta.targetID, d.meta.targetHostID, d.meta.targetName,
		d.meta.protocol, d.meta.family, d.meta.routeMode, d.meta.relayHostID, "",
		d.rounds, d.unavailRounds, d.sentCount, d.successCount, 0,
		d.minMs, d.meanWSum, d.meanWCnt, d.maxMs, d.p95Sum, d.p95Cnt, d.stddevWSum,
		resolvedDeltaStatus(d), histBlob, false,
	)
	return NetProbeAggRow{
		TimestampMs:  s.TimestampMs,
		TargetID:     s.TargetID,
		TargetHost:   s.TargetHost,
		TargetName:   s.TargetName,
		Protocol:     s.Protocol,
		Family:       s.Family,
		RouteMode:    s.RouteMode,
		RelayHostID:  s.RelayHostID,
		SentCount:    s.SentCount,
		SuccessCount: s.SuccessCount,
		StatusCode:   s.StatusCode,
		MinMs:        s.MinMs,
		MeanMs:       s.MeanMs,
		MaxMs:        s.MaxMs,
		P95Ms:        s.P95Ms,
		StdDevMs:     s.StdDevMs,
		HistBuckets:  s.HistBuckets,
		Rounds:       d.rounds,
	}
}

func buildAggRowFromMemSample(s model.NetProbeSample) NetProbeAggRow {
	var hist []uint32
	if len(s.HistBuckets) > 0 {
		hist = make([]uint32, len(s.HistBuckets))
		copy(hist, s.HistBuckets)
	}
	return NetProbeAggRow{
		TimestampMs:  s.TimestampMs,
		TargetID:     s.TargetID,
		TargetHost:   s.TargetHost,
		TargetName:   s.TargetName,
		Protocol:     s.Protocol,
		Family:       s.Family,
		RouteMode:    s.RouteMode,
		RelayHostID:  s.RelayHostID,
		SentCount:    s.SentCount,
		SuccessCount: s.SuccessCount,
		StatusCode:   s.StatusCode,
		MinMs:        s.MinMs,
		MeanMs:       s.MeanMs,
		MaxMs:        s.MaxMs,
		P95Ms:        s.P95Ms,
		StdDevMs:     s.StdDevMs,
		RawBlob:      s.RawSamplesBlob,
		HistBuckets:  hist,
		Rounds:       1,
	}
}

func (m *MetricsStore) mergeNetRawIntoRefs(
	sourceHostID string,
	sources []netShardSource,
	v1Items []deferredNetSample,
	refs []netSampleRef,
	mem []model.NetProbeSample,
	memByKey map[netRawSampleKey]model.NetProbeSample,
	minMemTs, maxMemTs int64,
) ([]deferredNetSample, []netSampleRef, error) {
	if len(mem) == 0 {
		return v1Items, refs, nil
	}
	if len(refs) == 0 {
		baseIdx := len(v1Items)
		out := make([]netSampleRef, len(mem))
		for i, s := range mem {
			hs := hydrateMemNetSample(sourceHostID, s)
			v1Items = append(v1Items, deferredNetSample{sample: hs, preHydrated: true})
			out[i] = netSampleRef{tsMs: hs.TimestampMs, tid: int64(baseIdx + i), sourceIdx: -1}
		}
		return v1Items, out, nil
	}

	var before, overlap, after []netSampleRef
	for _, r := range refs {
		if r.tsMs < minMemTs {
			before = append(before, r)
		} else if r.tsMs > maxMemTs {
			after = append(after, r)
		} else {
			overlap = append(overlap, r)
		}
	}
	mergedOverlap := make([]model.NetProbeSample, 0, len(overlap)+len(mem))
	if len(overlap) > 0 {
		hydrated, err := m.selectAndHydrateNetRefs(sourceHostID, sources, v1Items, overlap, 0)
		if err != nil {
			return nil, nil, err
		}
		for _, s := range hydrated {
			if _, dup := memByKey[makeNetRawSampleKey(s)]; dup {
				continue
			}
			mergedOverlap = append(mergedOverlap, s)
		}
	}
	for _, s := range mem {
		mergedOverlap = append(mergedOverlap, hydrateMemNetSample(sourceHostID, s))
	}
	sort.SliceStable(mergedOverlap, func(i, j int) bool {
		return mergedOverlap[i].TimestampMs < mergedOverlap[j].TimestampMs
	})
	baseIdx := len(v1Items)
	out := make([]netSampleRef, 0, len(before)+len(mergedOverlap)+len(after))
	out = append(out, before...)
	for i, s := range mergedOverlap {
		v1Items = append(v1Items, deferredNetSample{sample: s, preHydrated: true})
		out = append(out, netSampleRef{tsMs: s.TimestampMs, tid: int64(baseIdx + i), sourceIdx: -1})
	}
	out = append(out, after...)
	return v1Items, out, nil
}

func mergeNetRawIntoDeferred(
	sourceHostID string,
	disk []deferredNetSample,
	mem []model.NetProbeSample,
	memByKey map[netRawSampleKey]model.NetProbeSample,
	minMemTs, maxMemTs int64,
) []deferredNetSample {
	if len(mem) == 0 {
		return disk
	}
	out := make([]deferredNetSample, 0, len(disk)+len(mem))
	for _, d := range disk {
		ts := d.sample.TimestampMs
		if ts >= minMemTs && ts <= maxMemTs {
			if _, dup := memByKey[makeNetRawSampleKey(d.sample)]; dup {
				continue
			}
		}
		out = append(out, d)
	}
	for _, s := range mem {
		out = append(out, deferredNetSample{sample: hydrateMemNetSample(sourceHostID, s), preHydrated: true})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].sample.TimestampMs < out[j].sample.TimestampMs
	})
	return out
}
