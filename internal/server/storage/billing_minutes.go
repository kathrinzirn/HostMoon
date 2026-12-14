package storage

import (
	"database/sql"
	"sort"

	"hostmoon/pkg/model"
)

// 同一事务写入五分钟桶、可拆分的分钟明细和计数器游标。只保留账单留存窗口内的
// 明细，删除过期五分钟桶时由索引范围删除对应的至多五行。
const billingMinutesDDL = `
CREATE TABLE IF NOT EXISTS billing_1m (
	bucket_ms INTEGER PRIMARY KEY,
	rx_bytes INTEGER NOT NULL,
	tx_bytes INTEGER NOT NULL,
	covered_ms INTEGER NOT NULL,
	samples INTEGER NOT NULL,
	incomplete_intervals INTEGER NOT NULL
);
CREATE TRIGGER IF NOT EXISTS billing_minutes_delete AFTER DELETE ON billing_5m
BEGIN DELETE FROM billing_1m WHERE bucket_ms >= OLD.bucket_ms AND bucket_ms < OLD.bucket_ms+300000; END;`

type billingCounts struct {
	rxBytes, txBytes uint64
	coveredMs        int64
	samples          int
	incomplete       int
}

func (a *billingCounts) merge(other billingCounts) {
	a.rxBytes += other.rxBytes
	a.txBytes += other.txBytes
	a.coveredMs += other.coveredMs
	a.samples += other.samples
	a.incomplete += other.incomplete
}

type billingBucketAgg struct {
	bucketMs int64
	billingCounts
	parts [5]billingCounts
}

func (a *billingBucketAgg) addMinute(ms int64, part billingCounts) {
	a.billingCounts.merge(part)
	a.parts[(ms-a.bucketMs)/billingMinuteMs].merge(part)
}

func (a *billingBucketAgg) merge(other *billingBucketAgg) {
	a.bucketMs = other.bucketMs
	a.billingCounts.merge(other.billingCounts)
	for i, part := range other.parts {
		a.parts[i].merge(part)
	}
}

// 计数器差分的最大跨度为 24 小时。先除后乘，余数与时长相乘也不会溢出。
func billingShare(value uint64, elapsed, duration int64) uint64 {
	if elapsed <= 0 {
		return 0
	}
	if elapsed >= duration {
		return value
	}
	e, d := uint64(elapsed), uint64(duration)
	return value/d*e + (value%d*e+d/2)/d
}

func (a *billingBucketAgg) within(start, end int64) (billingCounts, *model.BillingBoundaryEstimate) {
	from := max(a.bucketMs, start)
	to := min(a.bucketMs+billingBucketMs, end)
	if from >= to {
		return billingCounts{}, nil
	}
	if to-from == billingBucketMs {
		return a.billingCounts, nil
	}
	var known, result billingCounts
	for i, part := range a.parts {
		known.merge(part)
		if part.samples == 0 {
			continue
		}
		ms := a.bucketMs + int64(i)*billingMinuteMs
		left, right := max(ms, from)-ms, min(ms+billingMinuteMs, to)-ms
		if left >= right {
			continue
		}
		if right-left < billingMinuteMs {
			// 仅滚动窗口的秒级端点可能位于分钟内。使用累计比例差，确保相邻区间守恒。
			share := func(n uint64) uint64 {
				return billingShare(n, right, billingMinuteMs) - billingShare(n, left, billingMinuteMs)
			}
			part.rxBytes, part.txBytes = share(part.rxBytes), share(part.txBytes)
			part.coveredMs = int64(share(uint64(part.coveredMs)))
		}
		result.merge(part)
	}

	// 升级或回滚跨越同一桶时，只对没有明细的剩余增量估算。若明细超过主桶，
	// 以已提交主桶为上限，绝不从孤立或损坏的明细凭空增加流量。
	if known.rxBytes > a.rxBytes || known.txBytes > a.txBytes || known.coveredMs > a.coveredMs {
		known, result = billingCounts{}, billingCounts{}
	}
	rx, tx := a.rxBytes-known.rxBytes, a.txBytes-known.txBytes
	if rx == 0 && tx == 0 && known.coveredMs == a.coveredMs && known.incomplete == a.incomplete {
		return result, nil
	}
	estimate := &model.BillingBoundaryEstimate{
		FromMs: a.bucketMs, ToMs: a.bucketMs + billingBucketMs, RxBytes: rx, TxBytes: tx,
		EstimatedRxBytes: billingShare(rx, to-a.bucketMs, billingBucketMs) - billingShare(rx, from-a.bucketMs, billingBucketMs),
		EstimatedTxBytes: billingShare(tx, to-a.bucketMs, billingBucketMs) - billingShare(tx, from-a.bucketMs, billingBucketMs),
	}
	result.merge(billingCounts{rxBytes: estimate.EstimatedRxBytes, txBytes: estimate.EstimatedTxBytes,
		samples: 1, incomplete: max(1, a.incomplete-known.incomplete)})
	return result, estimate
}

func (a *billingBucketAgg) loadMinutes(db *sql.DB) error {
	rows, err := db.Query(`SELECT bucket_ms,rx_bytes,tx_bytes,covered_ms,samples,incomplete_intervals
		FROM billing_1m WHERE bucket_ms >= ? AND bucket_ms < ?`, a.bucketMs, a.bucketMs+billingBucketMs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ms int64
		var part billingCounts
		if err := rows.Scan(&ms, &part.rxBytes, &part.txBytes, &part.coveredMs, &part.samples, &part.incomplete); err != nil {
			return err
		}
		a.parts[(ms-a.bucketMs)/billingMinuteMs].merge(part)
	}
	return rows.Err()
}

func applyBillingBucketAggs(tx *sql.Tx, aggs billingBuckets) error {
	if len(aggs) == 0 {
		return nil
	}
	keys := make([]int64, 0, len(aggs))
	for key := range aggs {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	prepare := func(table string) (*sql.Stmt, error) {
		return tx.Prepare(`INSERT INTO ` + table + `(bucket_ms, rx_bytes, tx_bytes, covered_ms, samples, incomplete_intervals)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(bucket_ms) DO UPDATE SET
			rx_bytes=rx_bytes+excluded.rx_bytes, tx_bytes=tx_bytes+excluded.tx_bytes,
			covered_ms=covered_ms+excluded.covered_ms, samples=samples+excluded.samples,
			incomplete_intervals=incomplete_intervals+excluded.incomplete_intervals`)
	}
	bucket, err := prepare("billing_5m")
	if err != nil {
		return err
	}
	defer bucket.Close()
	minute, err := prepare("billing_1m")
	if err != nil {
		return err
	}
	defer minute.Close()
	upsert := func(stmt *sql.Stmt, ms int64, a billingCounts) error {
		return requireOneRow(stmt.Exec(ms, a.rxBytes, a.txBytes, a.coveredMs, a.samples, a.incomplete))
	}
	for _, key := range keys {
		a := aggs[key]
		if err := upsert(bucket, key, a.billingCounts); err != nil {
			return err
		}
		for i, part := range a.parts {
			if part.samples == 0 {
				continue
			}
			if err := upsert(minute, key+int64(i)*billingMinuteMs, part); err != nil {
				return err
			}
		}
	}
	return nil
}
