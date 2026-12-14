package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

// 旧版本可能在某天只成功写入一层聚合时就标记全局完成，旧标记不能单独作为就绪依据。
// 每日核对结果与两层聚合在同一事务提交，升级时只重建仍有原始数据的日期。
const verifiedRollupKey = "backfill_verified_v2"
const verifiedDayPrefix = "backfill_day_v2:"

func markNetRollupReady(tx *sql.Tx) error {
	for _, key := range []string{"initial_backfill_done", verifiedRollupKey} {
		if err := requireOneRow(tx.Exec(`INSERT OR REPLACE INTO net_rollup_meta(key,val) VALUES (?,'1')`, key)); err != nil {
			return err
		}
	}
	return nil
}

func netRollupReady(db *sql.DB) bool {
	var ready bool
	err := db.QueryRow(`SELECT COUNT(*)=2 FROM net_rollup_meta WHERE key IN ('initial_backfill_done',?) AND val='1'`, verifiedRollupKey).Scan(&ready)
	return err == nil && ready
}

func (m *MetricsStore) invalidateNetRollupReady(entry *dbEntry) error {
	m.netRollupReadyCache.Delete(entry.key)
	_, err := entry.db.Exec(`DELETE FROM net_rollup_meta WHERE key IN ('initial_backfill_done',?)`, verifiedRollupKey)
	return err
}

// BackfillNetworkRollups 对每个源主机独立处理，一台失败不中断其他主机，也不会把失败报告为成功。
func (m *MetricsStore) BackfillNetworkRollups(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	hosts, err := os.ReadDir(filepath.Join(m.baseDir, "network"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failed []error
	filled := 0
	for _, host := range hosts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !host.IsDir() || !model.ValidID(host.Name()) {
			continue
		}
		n, err := m.backfillHostNetworkRollup(ctx, host.Name())
		filled += n
		if err != nil {
			failed = append(failed, fmt.Errorf("net rollup host %s: %w", host.Name(), err))
		}
	}
	if filled > 0 {
		log.Printf("[storage] net rollup backfill: %d host-day shards aggregated", filled)
	}
	return errors.Join(failed...)
}

func (m *MetricsStore) backfillHostNetworkRollup(ctx context.Context, source string) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	lock := m.netWriteLock(source)
	lock.Lock()
	days, err := m.startNetBackfillLocked(ctx, source)
	lock.Unlock()
	if err != nil || days == nil {
		return 0, err
	}

	// 每天单独加锁，避免整个回填过程占住分片锁。跨越 live_since_ms 的日期必须
	// 连同已落盘实时部分整桶覆盖，不能把旧版残留的半个桶再次累加。
	filled := 0
	for _, day := range days {
		if err := ctx.Err(); err != nil {
			return filled, err
		}
		lock.Lock()
		repaired, err := m.verifyNetDayLocked(ctx, source, day, false)
		lock.Unlock()
		if err != nil {
			return filled, fmt.Errorf("day %s: %w", day, err)
		}
		if repaired {
			filled++
		}
	}

	lock.Lock()
	defer lock.Unlock()
	rel := filepath.Join("network", source, "rollup.db")
	if !m.hasShard(rel) {
		return filled, ErrNotFound
	}
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return filled, err
	}
	defer m.releaseDB(entry)
	tx, err := entry.db.BeginTx(ctx, nil)
	if err != nil {
		return filled, err
	}
	defer tx.Rollback()
	for _, day := range days {
		var ok bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM net_rollup_backfill b JOIN net_rollup_meta m
			ON m.key=? || b.day WHERE b.day=?)`, verifiedDayPrefix, day).Scan(&ok); err != nil {
			return filled, err
		}
		if !ok {
			return filled, fmt.Errorf("day %s: missing verified network rollup", day)
		}
	}
	if err := markNetRollupReady(tx); err != nil {
		return filled, err
	}
	if err := tx.Commit(); err != nil {
		return filled, err
	}
	m.netRollupReadyCache.Store(rel, struct{}{})
	return filled, nil
}

func (m *MetricsStore) startNetBackfillLocked(ctx context.Context, source string) ([]string, error) {
	if err := m.flushNetMetricsLocked(source, true); err != nil {
		return nil, err
	}
	dir := filepath.Join("network", source)
	entries, err := os.ReadDir(filepath.Join(m.baseDir, dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rel := filepath.Join(dir, "rollup.db")
	if len(entries) == 0 && !m.hasShard(rel) {
		return nil, nil
	}
	entry, err := m.acquireNetRollupForWrite(rel)
	if err != nil {
		return nil, err
	}
	defer m.releaseDB(entry)
	if err := m.invalidateNetRollupReady(entry); err != nil {
		return nil, err
	}
	liveSince, err := readNetMetaInt(entry.db, "live_since_ms")
	if err != nil {
		return nil, err
	}
	if liveSince <= 0 {
		liveSince = m.nowUTC().UnixMilli()
		if err := requireOneRow(entry.db.ExecContext(ctx, `INSERT OR REPLACE INTO net_rollup_meta(key,val) VALUES ('live_since_ms',?)`, strconv.FormatInt(liveSince, 10))); err != nil {
			return nil, err
		}
	}
	m.netRollupLiveSinceSet.Store(rel, struct{}{})
	// 没有实时水位时，连恰好等于首次回填时间的样本也可能只存在于日分片。
	// 有水位的日期由启动恢复按桶核对，仍需单独补齐首个实时样本之前的数据。
	wm5, err := readNetMetaInt(entry.db, "rollup_5m_watermark_ms")
	if err != nil {
		return nil, err
	}
	wm1, err := readNetMetaInt(entry.db, "rollup_1h_watermark_ms")
	if err != nil {
		return nil, err
	}
	liveStarted := wm5 > 0 || wm1 > 0
	liveDay := time.UnixMilli(liveSince).UTC().Format("20060102")
	days := make([]string, 0, len(entries))
	for _, file := range entries {
		if !strings.HasPrefix(file.Name(), "raw_") || !strings.HasSuffix(file.Name(), ".db") {
			continue
		}
		day := strings.TrimSuffix(strings.TrimPrefix(file.Name(), "raw_"), ".db")
		if _, err := time.Parse("20060102", day); err != nil {
			return nil, err
		}
		if liveStarted && day > liveDay {
			continue
		}
		if liveStarted && day == liveDay {
			hasOlder, err := m.hasNetRawBefore(filepath.Join(dir, file.Name()), liveSince)
			if err != nil {
				return nil, err
			}
			if !hasOlder {
				continue
			}
		}
		days = append(days, day)
	}
	return days, nil
}

// 对空日期也保存明确的零计数，避免把合法的纯诊断分片与漏写的聚合混淆。
type netDayCounts struct {
	Buckets5m, Buckets1h                         int
	Rounds, Sent, Success, Timeouts, Unavailable int64
}

func (d *netDayCounts) matches(tx *sql.Tx, from, to int64) (bool, error) {
	for _, table := range []struct {
		name    string
		buckets int
	}{{"net_rollup_5m", d.Buckets5m}, {"net_rollup_1h", d.Buckets1h}} {
		var rows int
		var rounds, sent, success, timeouts, unavailable int64
		err := tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(rounds),0), COALESCE(SUM(sent_count),0), COALESCE(SUM(success_count),0),
			COALESCE(SUM(timeout_count),0), COALESCE(SUM(unavail_rounds),0) FROM `+table.name+` WHERE bucket_ms>=? AND bucket_ms<?`, from, to).
			Scan(&rows, &rounds, &sent, &success, &timeouts, &unavailable)
		if err != nil {
			return false, err
		}
		if rows != table.buckets || rounds != d.Rounds || sent != d.Sent || success != d.Success || timeouts != d.Timeouts || unavailable != d.Unavailable {
			return false, nil
		}
	}
	return true, nil
}

func (m *MetricsStore) verifyNetDayLocked(ctx context.Context, source, day string, beforePurge bool) (repaired bool, retErr error) {
	t, err := time.Parse("20060102", day)
	if err != nil {
		return false, err
	}
	from, to := t.UnixMilli(), t.AddDate(0, 0, 1).UnixMilli()
	rel := filepath.Join("network", source, "raw_"+day+".db")
	if !m.hasShard(rel) {
		return false, ErrNotFound
	}
	if err := m.flushNetMetricsLocked(source, true); err != nil {
		return false, err
	}
	entry, err := m.acquireNetRollupForWrite(filepath.Join("network", source, "rollup.db"))
	if err != nil {
		return false, err
	}
	defer m.releaseDB(entry)
	if beforePurge {
		defer func() {
			if retErr != nil {
				retErr = errors.Join(retErr, m.invalidateNetRollupReady(entry))
			}
		}()
	}
	tx, err := entry.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var expected netDayCounts
	if !beforePurge {
		var raw string
		err := tx.QueryRow(`SELECT m.val FROM net_rollup_backfill b JOIN net_rollup_meta m ON m.key=? || b.day WHERE b.day=?`, verifiedDayPrefix, day).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if err == nil && json.Unmarshal([]byte(raw), &expected) == nil {
			if ok, err := expected.matches(tx, from, to); err != nil || ok {
				return false, err
			}
		}
	}
	// 清理前始终与仍存在的原始行核对，不能只信旧的完成标记。
	expected = netDayCounts{}
	buf := hostNetRollupBuf{d5: make(map[rollupBucketKey]*netRollupDelta), d1h: make(map[rollupBucketKey]*netRollupDelta)}
	var outside bool
	if err := m.scanNetRawRange(ctx, rel, 0, func(s model.NetProbeSample) {
		if s.TimestampMs < from || s.TimestampMs >= to {
			outside = true
			return
		}
		buf.addSample(s)
		expected.Rounds++
		if s.StatusCode == "icmp_unavailable" {
			expected.Unavailable++
		} else {
			expected.Sent += int64(s.SentCount)
			expected.Success += int64(s.SuccessCount)
			expected.Timeouts += int64(s.TimeoutCount)
		}
	}); err != nil {
		return false, err
	}
	if outside {
		return false, fmt.Errorf("network raw timestamp outside shard %s", day)
	}
	expected.Buckets5m, expected.Buckets1h = len(buf.d5), len(buf.d1h)
	dc := newTxDictCache(entry)
	defer dc.close()
	if err := replaceNetRollupDeltas(tx, dc, "net_rollup_5m", buf.d5); err != nil {
		return false, err
	}
	if err := replaceNetRollupDeltas(tx, dc, "net_rollup_1h", buf.d1h); err != nil {
		return false, err
	}
	if ok, err := expected.matches(tx, from, to); err != nil {
		return false, err
	} else if !ok {
		return false, fmt.Errorf("network rollup counts do not match raw shard %s", day)
	}
	if err := requireOneRow(tx.Exec(`INSERT OR REPLACE INTO net_rollup_backfill(day,completed_at) VALUES(?,?)`, day, m.nowUTC().Format(time.RFC3339))); err != nil {
		return false, err
	}
	counts, err := json.Marshal(expected)
	if err != nil {
		return false, err
	}
	if err := requireOneRow(tx.Exec(`INSERT OR REPLACE INTO net_rollup_meta(key,val) VALUES(?,?)`, verifiedDayPrefix+day, string(counts))); err != nil {
		return false, err
	}
	dc.close()
	if err := tx.Commit(); err != nil {
		return false, err
	}
	dc.commit(entry)
	m.netBufMu.Lock()
	m.netRollupCommitGen[source]++
	m.netBufMu.Unlock()
	m.bumpHostNetWriteGen(source)
	return true, nil
}
