package storage

import (
	"container/heap"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hostmoon/pkg/model"
)

const (
	netSchemaUnknown uint32 = 0
	netSchemaV1      uint32 = 1 // 旧版宽表 net_raw
	netSchemaV2      uint32 = 2 // 新版字典化 net_target_dict + net_raw_v2 (WITHOUT ROWID)

	netV2NullNotNull  uint32 = 1 // 历史已建 V2 分片（dns/tcp/tls/relay_q 带 NOT NULL）
	netV2NullNullable uint32 = 2 // 新版 V2 分片（dns/tcp/tls/relay_q 允许 NULL，-1 存 NULL 省 32B/行）

	netRollup5mMs int64 = 5 * 60 * 1000
	netRollup1hMs int64 = 60 * 60 * 1000
)

// 旧版 V1 DDL（仅保留常量用于文档与测试构造旧分片兼容验证）。
const netRawDDL = `
CREATE TABLE IF NOT EXISTS net_raw (
	ts_ms INTEGER NOT NULL,
	target_id TEXT NOT NULL,
	target_host_id TEXT DEFAULT '',
	target_name TEXT NOT NULL,
	protocol TEXT NOT NULL,
	family TEXT NOT NULL,
	route_mode TEXT NOT NULL,
	relay_host_id TEXT DEFAULT '',
	resolved_ip TEXT DEFAULT '',
	sent_count INTEGER, success_count INTEGER, timeout_count INTEGER, reconnects INTEGER,
	loss_pct REAL, avail_pct REAL, status_code TEXT,
	min_ms REAL, mean_ms REAL, max_ms REAL, p95_ms REAL, stddev_ms REAL, m2 REAL,
	dns_ms REAL, tcp_ms REAL, tls_ms REAL, relay_q_ms REAL, carrier_warm INTEGER,
	raw_blob BLOB,
	hist_json TEXT DEFAULT '',
	PRIMARY KEY(target_id, ts_ms)
);
CREATE INDEX IF NOT EXISTS idx_net_raw_ts ON net_raw(ts_ms);`

// 新版 V2 字典化日分片 DDL：
// 1. 剥离每行重复的 target_id/target_host_id/target_name/protocol/family/route_mode/relay_host_id/resolved_ip 到单日仅几十行的字典表；
// 2. WITHOUT ROWID 聚簇主键 (tid, ts_ms)，消除独立主键索引与重复 ts 索引；
// 3. 有 raw_blob 时不冗余写入 hist_blob，仅无 raw_blob 时以稀疏 varint 二进制存储直方图。
const netRawV2DDL = `
CREATE TABLE IF NOT EXISTS net_target_dict (
	tid INTEGER PRIMARY KEY AUTOINCREMENT,
	target_id TEXT NOT NULL,
	target_host_id TEXT NOT NULL DEFAULT '',
	target_name TEXT NOT NULL DEFAULT '',
	protocol TEXT NOT NULL,
	family TEXT NOT NULL,
	route_mode TEXT NOT NULL,
	relay_host_id TEXT NOT NULL DEFAULT '',
	resolved_ip TEXT NOT NULL DEFAULT '',
	UNIQUE(target_id, protocol, family, route_mode, relay_host_id)
);
CREATE TABLE IF NOT EXISTS net_raw_v2 (
	tid INTEGER NOT NULL,
	ts_ms INTEGER NOT NULL,
	sent_count INTEGER NOT NULL DEFAULT 0,
	success_count INTEGER NOT NULL DEFAULT 0,
	timeout_count INTEGER NOT NULL DEFAULT 0,
	reconnects INTEGER NOT NULL DEFAULT 0,
	loss_pct REAL NOT NULL DEFAULT 0,
	avail_pct REAL NOT NULL DEFAULT 0,
	status_code INTEGER NOT NULL DEFAULT 0,
	min_ms REAL NOT NULL DEFAULT 0,
	mean_ms REAL NOT NULL DEFAULT 0,
	max_ms REAL NOT NULL DEFAULT 0,
	p95_ms REAL NOT NULL DEFAULT 0,
	stddev_ms REAL NOT NULL DEFAULT 0,
	m2 REAL NOT NULL DEFAULT 0,
	dns_ms REAL DEFAULT NULL,
	tcp_ms REAL DEFAULT NULL,
	tls_ms REAL DEFAULT NULL,
	relay_q_ms REAL DEFAULT NULL,
	carrier_warm INTEGER NOT NULL DEFAULT 0,
	raw_blob BLOB,
	hist_blob BLOB,
	PRIMARY KEY(tid, ts_ms)
) WITHOUT ROWID;`

// 网络冷热分层 Rollup DDL（network/<host>/rollup.db）：
// 5m 桶支撑 48h~90d 高精度趋势与直方图，1h 桶支撑 90d~365d 长期历史查询与直方图。
const netRollupDDL = `
PRAGMA auto_vacuum = INCREMENTAL;
CREATE TABLE IF NOT EXISTS net_rollup_meta (
	key TEXT PRIMARY KEY,
	val TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS net_rollup_backfill (
	day TEXT PRIMARY KEY,
	completed_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS net_target_dict (
	tid INTEGER PRIMARY KEY AUTOINCREMENT,
	target_id TEXT NOT NULL,
	target_host_id TEXT NOT NULL DEFAULT '',
	target_name TEXT NOT NULL DEFAULT '',
	protocol TEXT NOT NULL,
	family TEXT NOT NULL,
	route_mode TEXT NOT NULL,
	relay_host_id TEXT NOT NULL DEFAULT '',
	resolved_ip TEXT NOT NULL DEFAULT '',
	UNIQUE(target_id, protocol, family, route_mode, relay_host_id)
);
CREATE TABLE IF NOT EXISTS net_rollup_5m (
	tid INTEGER NOT NULL,
	bucket_ms INTEGER NOT NULL,
	rounds INTEGER NOT NULL DEFAULT 0,
	unavail_rounds INTEGER NOT NULL DEFAULT 0,
	sent_count INTEGER NOT NULL DEFAULT 0,
	success_count INTEGER NOT NULL DEFAULT 0,
	timeout_count INTEGER NOT NULL DEFAULT 0,
	min_ms REAL NOT NULL DEFAULT 0,
	mean_w_sum REAL NOT NULL DEFAULT 0,
	mean_w_cnt INTEGER NOT NULL DEFAULT 0,
	max_ms REAL NOT NULL DEFAULT 0,
	p95_sum REAL NOT NULL DEFAULT 0,
	p95_cnt INTEGER NOT NULL DEFAULT 0,
	stddev_w_sum REAL NOT NULL DEFAULT 0,
	last_status INTEGER NOT NULL DEFAULT 0,
	hist_blob BLOB,
	PRIMARY KEY(tid, bucket_ms)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS net_rollup_1h (
	tid INTEGER NOT NULL,
	bucket_ms INTEGER NOT NULL,
	rounds INTEGER NOT NULL DEFAULT 0,
	unavail_rounds INTEGER NOT NULL DEFAULT 0,
	sent_count INTEGER NOT NULL DEFAULT 0,
	success_count INTEGER NOT NULL DEFAULT 0,
	timeout_count INTEGER NOT NULL DEFAULT 0,
	min_ms REAL NOT NULL DEFAULT 0,
	mean_w_sum REAL NOT NULL DEFAULT 0,
	mean_w_cnt INTEGER NOT NULL DEFAULT 0,
	max_ms REAL NOT NULL DEFAULT 0,
	p95_sum REAL NOT NULL DEFAULT 0,
	p95_cnt INTEGER NOT NULL DEFAULT 0,
	stddev_w_sum REAL NOT NULL DEFAULT 0,
	last_status INTEGER NOT NULL DEFAULT 0,
	hist_blob BLOB,
	PRIMARY KEY(tid, bucket_ms)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_net_rollup_5m_ts ON net_rollup_5m(bucket_ms);
CREATE INDEX IF NOT EXISTS idx_net_rollup_1h_ts ON net_rollup_1h(bucket_ms);`

func encodeNetStatus(code string) any {
	switch code {
	case "", "ok":
		return int64(0)
	case "degraded":
		return int64(1)
	case "timeout":
		return int64(2)
	case "icmp_unavailable":
		return int64(3)
	case "dns_error":
		return int64(4)
	default:
		return code
	}
}

func decodeNetStatus(v any) string {
	switch x := v.(type) {
	case int64:
		switch x {
		case 0:
			return "ok"
		case 1:
			return "degraded"
		case 2:
			return "timeout"
		case 3:
			return "icmp_unavailable"
		case 4:
			return "dns_error"
		default:
			return strconv.FormatInt(x, 10)
		}
	case string:
		if x == "" {
			return "ok"
		}
		return x
	case []byte:
		if len(x) == 0 {
			return "ok"
		}
		return string(x)
	default:
		return "ok"
	}
}

func detectNetRawSchema(e *dbEntry) uint32 {
	if e == nil {
		return netSchemaUnknown
	}
	if v := e.netSchema.Load(); v != netSchemaUnknown {
		return v
	}
	if e.store != nil {
		if v, ok := e.store.netSchemaCache.Load(e.key); ok {
			s := v.(uint32)
			e.netSchema.Store(s)
			return s
		}
	}
	rows, err := e.db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name IN ('net_raw_v2', 'net_raw')`)
	if err != nil {
		return netSchemaUnknown
	}
	defer rows.Close()
	hasV1, hasV2 := false, false
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			if name == "net_raw_v2" {
				hasV2 = true
			} else if name == "net_raw" {
				hasV1 = true
			}
		}
	}
	if hasV2 {
		e.netSchema.Store(netSchemaV2)
		if e.store != nil {
			e.store.netSchemaCache.Store(e.key, netSchemaV2)
		}
		return netSchemaV2
	}
	if hasV1 {
		e.netSchema.Store(netSchemaV1)
		if e.store != nil {
			e.store.netSchemaCache.Store(e.key, netSchemaV1)
		}
		return netSchemaV1
	}
	return netSchemaUnknown
}

func detectNetRawV2NullableDB(db *sql.DB) bool {
	if db == nil {
		return false
	}
	rows, err := db.Query(`PRAGMA table_info(net_raw_v2)`)
	if err != nil {
		return false
	}
	defer rows.Close()
	checked := 0
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk) != nil {
			continue
		}
		switch strings.ToLower(name) {
		case "dns_ms", "tcp_ms", "tls_ms", "relay_q_ms":
			if notNull != 0 {
				return false
			}
			checked++
		}
	}
	return checked == 4
}

func detectNetRawV2Nullable(e *dbEntry, db *sql.DB) bool {
	if e != nil {
		switch e.netV2Nullable.Load() {
		case netV2NullNullable:
			return true
		case netV2NullNotNull:
			return false
		}
		if e.store != nil {
			if v, ok := e.store.netV2NullableCache.Load(e.key); ok {
				n := v.(uint32)
				e.netV2Nullable.Store(n)
				return n == netV2NullNullable
			}
		}
		ok := detectNetRawV2NullableDB(e.db)
		state := netV2NullNotNull
		if ok {
			state = netV2NullNullable
		}
		e.netV2Nullable.Store(state)
		if e.store != nil {
			e.store.netV2NullableCache.Store(e.key, state)
		}
		return ok
	}
	return detectNetRawV2NullableDB(db)
}

func nullableNegOne(v float64, allowNull bool) any {
	if allowNull && v == -1 {
		return nil
	}
	return v
}

type netTargetKey struct {
	targetID    string
	protocol    string
	family      string
	routeMode   string
	relayHostID string
}

type netDictMeta struct {
	netTargetKey
	targetHostID string
	targetName   string
	resolvedIP   string
}

type netDictEntry struct {
	tid          int64
	targetHostID string
	targetName   string
	resolvedIP   string
}

// txDictCache 在单个 SQL 事务内复用 dbEntry 的 copy-on-write 不可变 net_target_dict 快照：
// 1. 读路径直接引用不可变快照，免去每次 flush 整表深拷贝；
// 2. 仅当 tid 不存在或非空元数据字段真正变化时才惰性 tx.Prepare 并执行 INSERT/UPDATE；
// 3. 新写入/变更先暂存于 pending，仅在 tx.Commit() 成功后复制并原子替换 entry.dictCache。
type txDictCache struct {
	base    map[netTargetKey]netDictEntry
	pending map[netTargetKey]netDictEntry
	stmt    *sql.Stmt
}

func newTxDictCache(entry *dbEntry) *txDictCache {
	dc := &txDictCache{}
	if entry != nil {
		entry.dictMu.Lock()
		dc.base = entry.dictCache
		entry.dictMu.Unlock()
	}
	return dc
}

func (dc *txDictCache) close() {
	if dc != nil && dc.stmt != nil {
		_ = dc.stmt.Close()
		dc.stmt = nil
	}
}

func dictMetaUnchanged(cur netDictEntry, meta netDictMeta) bool {
	if meta.targetHostID != "" && meta.targetHostID != cur.targetHostID {
		return false
	}
	if meta.targetName != "" && meta.targetName != cur.targetName {
		return false
	}
	if meta.resolvedIP != "" && meta.resolvedIP != cur.resolvedIP {
		return false
	}
	return true
}

func (dc *txDictCache) lookup(k netTargetKey) (netDictEntry, bool) {
	if dc.pending != nil {
		if v, ok := dc.pending[k]; ok {
			return v, true
		}
	}
	if dc.base != nil {
		if v, ok := dc.base[k]; ok {
			return v, true
		}
	}
	return netDictEntry{}, false
}

func (dc *txDictCache) upsert(tx *sql.Tx, meta netDictMeta) (int64, error) {
	cur, ok := dc.lookup(meta.netTargetKey)
	if ok && dictMetaUnchanged(cur, meta) {
		return cur.tid, nil
	}
	if dc.stmt == nil {
		stmt, err := tx.Prepare(`INSERT INTO net_target_dict(
		target_id, target_host_id, target_name, protocol, family, route_mode, relay_host_id, resolved_ip
	) VALUES (?,?,?,?,?,?,?,?)
	ON CONFLICT(target_id, protocol, family, route_mode, relay_host_id) DO UPDATE SET
		target_host_id = CASE WHEN excluded.target_host_id != '' THEN excluded.target_host_id ELSE target_host_id END,
		target_name = CASE WHEN excluded.target_name != '' THEN excluded.target_name ELSE target_name END,
		resolved_ip = CASE WHEN excluded.resolved_ip != '' THEN excluded.resolved_ip ELSE resolved_ip END
	RETURNING tid, target_host_id, target_name, resolved_ip`)
		if err != nil {
			return 0, err
		}
		dc.stmt = stmt
	}
	var tid int64
	var savedHost, savedName, savedIP string
	err := dc.stmt.QueryRow(
		meta.targetID, meta.targetHostID, meta.targetName, meta.protocol, meta.family, meta.routeMode, meta.relayHostID, meta.resolvedIP,
	).Scan(&tid, &savedHost, &savedName, &savedIP)
	if err != nil {
		return 0, err
	}
	if dc.pending == nil {
		dc.pending = make(map[netTargetKey]netDictEntry, 16)
	}
	dc.pending[meta.netTargetKey] = netDictEntry{
		tid:          tid,
		targetHostID: savedHost,
		targetName:   savedName,
		resolvedIP:   savedIP,
	}
	return tid, nil
}

func (dc *txDictCache) commit(entry *dbEntry) {
	if entry == nil || len(dc.pending) == 0 {
		return
	}
	entry.dictMu.Lock()
	next := make(map[netTargetKey]netDictEntry, len(entry.dictCache)+len(dc.pending))
	for k, v := range entry.dictCache {
		next[k] = v
	}
	for k, v := range dc.pending {
		next[k] = v
	}
	entry.dictCache = next
	entry.dictMu.Unlock()
}

// extractSampleHist 提取样本对应的 32 桶直方图，用于 Rollup 聚合或无 raw_blob 时回退保存。
func extractSampleHist(s *model.NetProbeSample) []uint32 {
	if len(s.HistBuckets) > 0 {
		return s.HistBuckets
	}
	if len(s.RawSamplesBlob) > 0 {
		raw := model.DecodeRawSamplesMs(s.RawSamplesBlob)
		if len(raw) > 0 {
			return model.BuildHistBuckets(raw)
		}
	}
	if len(s.RawSamplesMs) > 0 {
		return model.BuildHistBuckets(s.RawSamplesMs)
	}
	if s.SuccessCount > 0 && s.MeanMs > 0 {
		b := make([]uint32, len(model.HistBoundsMs))
		for i := 0; i < s.SuccessCount; i++ {
			model.AddSampleToHist(b, s.MeanMs)
		}
		return b
	}
	return nil
}

type netRollupDelta struct {
	meta          netDictMeta
	bucketMs      int64
	rounds        int
	unavailRounds int
	sentCount     int
	successCount  int
	timeoutCount  int
	minMs         float64
	meanWSum      float64
	meanWCnt      int
	maxMs         float64
	p95Sum        float64
	p95Cnt        int
	stddevWSum    float64
	lastTsMs      int64
	lastStatus    string
	hist          []uint32
}

func (d *netRollupDelta) addSample(s model.NetProbeSample, hist []uint32) {
	if s.TargetHost != "" {
		d.meta.targetHostID = s.TargetHost
	}
	if s.TargetName != "" {
		d.meta.targetName = s.TargetName
	}
	if s.ResolvedIP != "" {
		d.meta.resolvedIP = s.ResolvedIP
	}
	d.rounds++
	if s.TimestampMs >= d.lastTsMs {
		d.lastTsMs = s.TimestampMs
		if s.StatusCode != "" {
			d.lastStatus = s.StatusCode
		}
	}
	if s.StatusCode == "icmp_unavailable" {
		d.unavailRounds++
		return
	}
	d.sentCount += s.SentCount
	d.successCount += s.SuccessCount
	d.timeoutCount += s.TimeoutCount
	if s.SuccessCount > 0 {
		if s.MinMs > 0 && (d.minMs <= 0 || s.MinMs < d.minMs) {
			d.minMs = s.MinMs
		}
		if s.MaxMs > d.maxMs {
			d.maxMs = s.MaxMs
		}
		if s.MeanMs > 0 {
			d.meanWSum += s.MeanMs * float64(s.SuccessCount)
			d.meanWCnt += s.SuccessCount
			if d.minMs <= 0 {
				d.minMs = s.MeanMs
			}
			if d.maxMs <= 0 {
				d.maxMs = s.MeanMs
			}
		}
		if s.P95Ms > 0 {
			d.p95Sum += s.P95Ms
			d.p95Cnt++
		} else if s.MeanMs > 0 {
			d.p95Sum += s.MeanMs
			d.p95Cnt++
		}
		if s.StdDevMs > 0 {
			d.stddevWSum += s.StdDevMs * float64(s.SuccessCount)
		}
		if len(hist) > 0 {
			d.hist = model.MergeHistBuckets(d.hist, hist)
		}
	}
}

func (m *MetricsStore) netWriteLock(sourceHostID string) *sync.Mutex {
	return m.hostWriteLock("net:" + sourceHostID)
}

func (m *MetricsStore) WriteNetProbeSamples(sourceHostID string, samples []model.NetProbeSample) error {
	if len(samples) == 0 {
		return nil
	}
	if err := model.SafeHostID(sourceHostID); err != nil {
		return err
	}

	nwLock := m.netWriteLock(sourceHostID)
	nwLock.Lock()
	defer nwLock.Unlock()

	prefix := filepath.Join("network", sourceHostID) + string(filepath.Separator)
	m.mu.Lock()
	purging := m.isPurgingLocked(prefix)
	m.mu.Unlock()
	if purging {
		return ErrShardPurging
	}

	// 网关在本方法成功后即确认接收。首次水位恢复必须发生在追加之前，
	// 避免无法恢复的分片仍然 ACK 小批次或在重发时反复累积相同样本。
	if err := m.ensureNetRollupRecoveredLocked(sourceHostID); err != nil {
		m.netBufMu.Lock()
		stats := m.netIngest[sourceHostID]
		stats.FlushFailures++
		m.netIngest[sourceHostID] = stats
		m.netBufMu.Unlock()
		return err
	}

	nowMs := m.nowUTC().UnixMilli()
	const maxFutureSkewMs = 10 * 60 * 1000
	norm := make([]model.NetProbeSample, len(samples))
	for i, s := range samples {
		// 时钟边界保护：非正时间戳或超前未来 10 分钟的异常时间戳钳制为控制面当前时间，防建立未来日分片（P2-06）
		if s.TimestampMs <= 0 || s.TimestampMs > nowMs+maxFutureSkewMs {
			s.TimestampMs = nowMs
		}
		norm[i] = s
	}

	m.netBufMu.Lock()
	buf := append(m.netPending[sourceHostID], norm...)
	m.netPending[sourceHostID] = buf
	st := m.netIngest[sourceHostID]
	st.ReceivedRows += uint64(len(samples))
	st.LastReceivedMs = nowMs
	m.netIngest[sourceHostID] = st
	shouldFlush := len(buf) >= netFlushMaxRows || m.closed.Load()
	m.netBufMu.Unlock()

	m.netWriteGen.Add(1)
	m.bumpHostNetWriteGen(sourceHostID)
	if shouldFlush {
		return m.flushNetMetricsLocked(sourceHostID, m.closed.Load())
	}
	m.ensureFlushWorker()
	return nil
}

// FlushNetMetrics 强制将指定源主机的网络探测内存写缓冲（含活跃未封口 5m/1h Rollup 缓冲）落盘（无待写且无在途 flush 时零锁竞争快速返回）。
func (m *MetricsStore) FlushNetMetrics(sourceHostID string) error {
	return m.flushNetMetrics(sourceHostID, true)
}

func (m *MetricsStore) flushNetMetrics(sourceHostID string, forceRollup bool) error {
	if sourceHostID == "" {
		return nil
	}
	nowMs := m.nowUTC().UnixMilli()
	nowWall := time.Now()
	m.netBufMu.Lock()
	hasRaw := len(m.netPending[sourceHostID]) > 0 || m.netFlushing[sourceHostID] > 0
	rb := m.netRollupPending[sourceHostID]
	hasRollup := rb.entryCount() > 0 && (forceRollup || m.netRollupTotalEntries >= netRollupGlobalMaxEntries || rb.hasDueBuckets(nowMs, nowWall))
	if forceRollup && m.netRollupFlushing[sourceHostID].entryCount() > 0 {
		hasRollup = true
	}
	m.netBufMu.Unlock()
	if !hasRaw && !hasRollup {
		return nil
	}
	nwLock := m.netWriteLock(sourceHostID)
	nwLock.Lock()
	defer nwLock.Unlock()
	return m.flushNetMetricsLocked(sourceHostID, forceRollup)
}

func (m *MetricsStore) finishNetRawFlushFail(sourceHostID string, batch []model.NetProbeSample, requeue bool) {
	const maxRequeue = netFlushMaxRows * 4
	m.netBufMu.Lock()
	st := m.netIngest[sourceHostID]
	if requeue {
		st.FlushFailures++
	}
	lost := len(batch)
	if requeue && len(batch) > 0 {
		cur := m.netPending[sourceHostID]
		if len(batch)+len(cur) <= maxRequeue {
			merged := make([]model.NetProbeSample, 0, len(batch)+len(cur))
			merged = append(merged, batch...)
			merged = append(merged, cur...)
			m.netPending[sourceHostID] = merged
			lost = 0
		}
	}
	st.DroppedRows += uint64(lost)
	m.netIngest[sourceHostID] = st
	delete(m.netFlushingBatch, sourceHostID)
	if m.netFlushing[sourceHostID] <= 1 {
		delete(m.netFlushing, sourceHostID)
	} else {
		m.netFlushing[sourceHostID]--
	}
	m.netBufMu.Unlock()
}

func (m *MetricsStore) flushNetMetricsLocked(sourceHostID string, forceRollup bool) error {
	if err := m.ensureNetRollupRecoveredLocked(sourceHostID); err != nil {
		return err
	}
	m.netBufMu.Lock()
	samples := m.netPending[sourceHostID]
	if len(samples) > 0 {
		delete(m.netPending, sourceHostID)
		m.netFlushingBatch[sourceHostID] = samples
		m.netFlushing[sourceHostID]++
	}
	m.netBufMu.Unlock()

	nowMs := m.nowUTC().UnixMilli()
	nowWall := time.Now()

	if len(samples) > 0 {
		byDay := make(map[string][]model.NetProbeSample, 2)
		var days []string
		var rollupBatch []model.NetProbeSample
		var minLiveTs int64

		for _, s := range samples {
			day := time.UnixMilli(s.TimestampMs).UTC().Format("20060102")
			if _, exists := byDay[day]; !exists {
				days = append(days, day)
			}
			byDay[day] = append(byDay[day], s)
			if !strings.HasPrefix(s.TargetID, "diag_") {
				rollupBatch = append(rollupBatch, s)
				if minLiveTs == 0 || s.TimestampMs < minLiveTs {
					minLiveTs = s.TimestampMs
				}
			}
		}
		sort.Strings(days)

		for _, day := range days {
			rel := filepath.Join("network", sourceHostID, "raw_"+day+".db")
			if err := m.writeNetRawDay(rel, byDay[day]); err != nil {
				m.finishNetRawFlushFail(sourceHostID, samples, !errors.Is(err, ErrShardPurging))
				return err
			}
		}

		// B11：raw 日分片提交后，在锁外聚合 rollup delta，再于 netBufMu 锁内原子交接 netFlushingBatch -> netRollupPending
		batchRollup := buildNetRollupBufFromSamples(rollupBatch, minLiveTs)
		m.netBufMu.Lock()
		st := m.netIngest[sourceHostID]
		st.CommittedRows += uint64(len(samples))
		st.LastCommitMs = m.nowUTC().UnixMilli()
		m.netIngest[sourceHostID] = st
		delete(m.netFlushingBatch, sourceHostID)
		if m.netFlushing[sourceHostID] <= 1 {
			delete(m.netFlushing, sourceHostID)
		} else {
			m.netFlushing[sourceHostID]--
		}
		if batchRollup != nil && batchRollup.entryCount() > 0 {
			dst := m.netRollupPending[sourceHostID]
			if dst == nil {
				dst = &hostNetRollupBuf{}
				m.netRollupPending[sourceHostID] = dst
			}
			m.netRollupTotalEntries += dst.mergeFrom(batchRollup, nowMs, nowWall)
		}
		m.netBufMu.Unlock()
	}

	m.netBufMu.Lock()
	rb := m.netRollupPending[sourceHostID]
	due, removed, wm5, wm1h := rb.splitDue(forceRollup, m.netRollupTotalEntries >= netRollupGlobalMaxEntries, nowMs, nowWall)
	if due == nil || due.entryCount() == 0 {
		m.netBufMu.Unlock()
		return nil
	}
	m.netRollupTotalEntries -= removed
	if m.netRollupTotalEntries < 0 {
		m.netRollupTotalEntries = 0
	}
	if rb.entryCount() == 0 {
		delete(m.netRollupPending, sourceHostID)
	}
	m.netRollupFlushing[sourceHostID] = due
	m.netBufMu.Unlock()

	err := m.writeNetRollupDeltasToDB(sourceHostID, due, wm5, wm1h)
	m.netBufMu.Lock()
	delete(m.netRollupFlushing, sourceHostID)
	if err != nil {
		if !errors.Is(err, ErrShardPurging) {
			st := m.netIngest[sourceHostID]
			st.FlushFailures++
			m.netIngest[sourceHostID] = st
			dst := m.netRollupPending[sourceHostID]
			if dst == nil {
				dst = &hostNetRollupBuf{}
				m.netRollupPending[sourceHostID] = dst
			}
			m.netRollupTotalEntries += dst.mergeFrom(due, nowMs, nowWall)
		}
		m.netBufMu.Unlock()
		return err
	}
	m.netRollupCommitGen[sourceHostID]++
	m.netBufMu.Unlock()
	return nil
}

// NetWriteGen 返回网络探测样本写入代数（每次 WriteNetProbeSamples 原子递增），供游客投影等跳过无新样本的重复聚合。
func (m *MetricsStore) NetWriteGen() uint64 {
	return m.netWriteGen.Load()
}

func (m *MetricsStore) bumpHostNetWriteGen(hostID string) {
	if hostID == "" {
		return
	}
	if v, ok := m.hostNetWriteGen.Load(hostID); ok {
		v.(*atomic.Uint64).Add(1)
		return
	}
	counter := &atomic.Uint64{}
	actual, _ := m.hostNetWriteGen.LoadOrStore(hostID, counter)
	actual.(*atomic.Uint64).Add(1)
}

// HostNetWriteGen 返回指定源主机的网络探测样本写入代数（每次该主机写入或清理分片成功递增）。
func (m *MetricsStore) HostNetWriteGen(hostID string) uint64 {
	if v, ok := m.hostNetWriteGen.Load(hostID); ok {
		return v.(*atomic.Uint64).Load()
	}
	return 0
}

func (m *MetricsStore) writeNetRawDay(rel string, batch []model.NetProbeSample) error {
	var entry *dbEntry
	var err error
	var schema uint32

	if m.hasShard(rel) {
		entry, err = m.acquireDB(rel, "", false)
		if err != nil {
			return err
		}
		defer m.releaseDB(entry)
		schema = detectNetRawSchema(entry)
		if schema == netSchemaUnknown {
			if _, err := entry.db.Exec(netRawV2DDL); err != nil {
				return fmt.Errorf("init net_raw_v2 %s: %w", rel, err)
			}
			entry.netSchema.Store(netSchemaV2)
			entry.netV2Nullable.Store(netV2NullNullable)
			m.netSchemaCache.Store(rel, netSchemaV2)
			m.netV2NullableCache.Store(rel, netV2NullNullable)
			schema = netSchemaV2
		}
	} else {
		entry, err = m.acquireDB(rel, netRawV2DDL, false)
		if err != nil {
			return err
		}
		defer m.releaseDB(entry)
		entry.netSchema.Store(netSchemaV2)
		entry.netV2Nullable.Store(netV2NullNullable)
		m.netSchemaCache.Store(rel, netSchemaV2)
		m.netV2NullableCache.Store(rel, netV2NullNullable)
		schema = netSchemaV2
	}

	if schema == netSchemaV1 {
		return m.writeNetRawDayV1(entry.db, batch)
	}
	return m.writeNetRawDayV2WithEntry(entry.db, entry, batch)
}

// writeNetRawDayV1 向已存在的旧版 V1 日分片兼容追加数据；当存在 raw_blob 时不再冗余写入文本 hist_json。
func (m *MetricsStore) writeNetRawDayV1(db *sql.DB, batch []model.NetProbeSample) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO net_raw(
		ts_ms, target_id, target_host_id, target_name, protocol, family, route_mode, relay_host_id, resolved_ip,
		sent_count, success_count, timeout_count, reconnects, loss_pct, avail_pct, status_code,
		min_ms, mean_ms, max_ms, p95_ms, stddev_ms, m2,
		dns_ms, tcp_ms, tls_ms, relay_q_ms, carrier_warm, raw_blob, hist_json
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, s := range batch {
		cw := 0
		if s.CarrierWarm {
			cw = 1
		}
		// P1 瘦身：存在紧凑 raw_blob 时读取可按需重算直方图，不再冗余落盘 40~90B 文本 hist_json
		hj := ""
		if len(s.RawSamplesBlob) == 0 && len(s.HistBuckets) > 0 {
			b, _ := json.Marshal(s.HistBuckets)
			hj = string(b)
		}
		if _, err := stmt.Exec(
			s.TimestampMs, s.TargetID, s.TargetHost, s.TargetName, string(s.Protocol), s.Family, string(s.RouteMode), s.RelayHostID, s.ResolvedIP,
			s.SentCount, s.SuccessCount, s.TimeoutCount, s.Reconnects, s.LossPct, s.AvailPct, s.StatusCode,
			s.MinMs, s.MeanMs, s.MaxMs, s.P95Ms, s.StdDevMs, s.M2,
			s.DNSMs, s.TCPConnectMs, s.TLSHandMs, s.RelayQueueMs, cw, s.RawSamplesBlob, hj,
		); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.netFlushTxCount.Add(1)
	return nil
}

// writeNetRawDayV2 向新版字典化 WITHOUT ROWID 分片写入网络探测原始样本（保留无 entry 签名兼容既有单测）。
func (m *MetricsStore) writeNetRawDayV2(db *sql.DB, batch []model.NetProbeSample) error {
	return m.writeNetRawDayV2WithEntry(db, nil, batch)
}

func (m *MetricsStore) writeNetRawDayV2WithEntry(db *sql.DB, entry *dbEntry, batch []model.NetProbeSample) error {
	allowNull := detectNetRawV2Nullable(entry, db)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	dc := newTxDictCache(entry)
	defer dc.close()
	type resolvedSample struct {
		tid int64
		idx int
	}
	ordered := make([]resolvedSample, len(batch))
	for i := range batch {
		s := &batch[i]
		meta := netDictMeta{
			netTargetKey: netTargetKey{
				targetID:    s.TargetID,
				protocol:    string(s.Protocol),
				family:      s.Family,
				routeMode:   string(s.RouteMode),
				relayHostID: s.RelayHostID,
			},
			targetHostID: s.TargetHost,
			targetName:   s.TargetName,
			resolvedIP:   s.ResolvedIP,
		}
		tid, err := dc.upsert(tx, meta)
		if err != nil {
			return err
		}
		ordered[i] = resolvedSample{tid: tid, idx: i}
	}
	// 按 WITHOUT ROWID 主键 (tid, ts_ms) 排序写入，提升 B-Tree 叶子页局部性、降低随机页写放大
	if len(ordered) > 1 {
		sort.SliceStable(ordered, func(i, j int) bool {
			if ordered[i].tid != ordered[j].tid {
				return ordered[i].tid < ordered[j].tid
			}
			return batch[ordered[i].idx].TimestampMs < batch[ordered[j].idx].TimestampMs
		})
	}

	stmt, err := tx.Prepare(`INSERT INTO net_raw_v2(
		tid, ts_ms, sent_count, success_count, timeout_count, reconnects, loss_pct, avail_pct, status_code,
		min_ms, mean_ms, max_ms, p95_ms, stddev_ms, m2,
		dns_ms, tcp_ms, tls_ms, relay_q_ms, carrier_warm, raw_blob, hist_blob
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(tid, ts_ms) DO UPDATE SET
		sent_count = excluded.sent_count,
		success_count = excluded.success_count,
		timeout_count = excluded.timeout_count,
		reconnects = excluded.reconnects,
		loss_pct = excluded.loss_pct,
		avail_pct = excluded.avail_pct,
		status_code = excluded.status_code,
		min_ms = excluded.min_ms,
		mean_ms = excluded.mean_ms,
		max_ms = excluded.max_ms,
		p95_ms = excluded.p95_ms,
		stddev_ms = excluded.stddev_ms,
		m2 = excluded.m2,
		dns_ms = excluded.dns_ms,
		tcp_ms = excluded.tcp_ms,
		tls_ms = excluded.tls_ms,
		relay_q_ms = excluded.relay_q_ms,
		carrier_warm = excluded.carrier_warm,
		raw_blob = excluded.raw_blob,
		hist_blob = excluded.hist_blob`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, item := range ordered {
		s := batch[item.idx]
		cw := 0
		if s.CarrierWarm {
			cw = 1
		}
		var histBlob []byte
		if len(s.RawSamplesBlob) == 0 && len(s.HistBuckets) > 0 {
			histBlob = model.EncodeHistBuckets(s.HistBuckets)
		}
		if _, err := stmt.Exec(
			item.tid, s.TimestampMs,
			s.SentCount, s.SuccessCount, s.TimeoutCount, s.Reconnects, s.LossPct, s.AvailPct, encodeNetStatus(s.StatusCode),
			s.MinMs, s.MeanMs, s.MaxMs, s.P95Ms, s.StdDevMs, s.M2,
			nullableNegOne(s.DNSMs, allowNull),
			nullableNegOne(s.TCPConnectMs, allowNull),
			nullableNegOne(s.TLSHandMs, allowNull),
			nullableNegOne(s.RelayQueueMs, allowNull),
			cw, s.RawSamplesBlob, histBlob,
		); err != nil {
			return err
		}
	}
	dc.close()
	if err := tx.Commit(); err != nil {
		return err
	}
	dc.commit(entry)
	m.netFlushTxCount.Add(1)
	return nil
}

type rollupBucketKey struct {
	netTargetKey
	bucketMs int64
}

func (m *MetricsStore) hasUnbackfilledRawBefore(sourceHostID string, liveSinceMs int64) bool {
	if liveSinceMs <= 0 {
		return false
	}
	dir := filepath.Join(m.baseDir, "network", sourceHostID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	liveDay := time.UnixMilli(liveSinceMs).UTC().Format("20060102")
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "raw_") && strings.HasSuffix(name, ".db") {
			day := strings.TrimSuffix(strings.TrimPrefix(name, "raw_"), ".db")
			if day < liveDay {
				return true
			}
			if day == liveDay {
				found, err := m.hasNetRawBefore(filepath.Join("network", sourceHostID, name), liveSinceMs)
				if err != nil || found {
					return true
				}
			}
		}
	}
	return false
}

func applyNetRollupDeltas(tx *sql.Tx, dc *txDictCache, table string, deltas map[rollupBucketKey]*netRollupDelta) error {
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

	selStmt, err := tx.Prepare(`SELECT rounds, unavail_rounds, sent_count, success_count, timeout_count,
		min_ms, mean_w_sum, mean_w_cnt, max_ms, p95_sum, p95_cnt, stddev_w_sum, last_status, hist_blob
		FROM ` + table + ` WHERE tid = ? AND bucket_ms = ?`)
	if err != nil {
		return err
	}
	defer selStmt.Close()

	// ON CONFLICT DO UPDATE 原地更新主表行，避免 INSERT OR REPLACE 对 WITHOUT ROWID 二级索引 idx_net_rollup_*_ts 先删后插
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
		tid := item.tid
		d := item.d
		var (
			rounds, unavail, sent, succ, timeout int
			minMs, meanWSum, maxMs, p95Sum       float64
			meanWCnt, p95Cnt                     int
			stdWSum                              float64
			rawStatus                            any
			oldHistBlob                          []byte
		)
		err = selStmt.QueryRow(tid, d.bucketMs).Scan(
			&rounds, &unavail, &sent, &succ, &timeout,
			&minMs, &meanWSum, &meanWCnt, &maxMs, &p95Sum, &p95Cnt, &stdWSum, &rawStatus, &oldHistBlob,
		)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		mergedHist := d.hist
		lastStatus := d.lastStatus
		if err == nil {
			rounds += d.rounds
			unavail += d.unavailRounds
			sent += d.sentCount
			succ += d.successCount
			timeout += d.timeoutCount
			if d.minMs > 0 && (minMs <= 0 || d.minMs < minMs) {
				minMs = d.minMs
			}
			if d.maxMs > maxMs {
				maxMs = d.maxMs
			}
			meanWSum += d.meanWSum
			meanWCnt += d.meanWCnt
			p95Sum += d.p95Sum
			p95Cnt += d.p95Cnt
			stdWSum += d.stddevWSum
			if lastStatus == "" {
				lastStatus = decodeNetStatus(rawStatus)
			}
			if len(oldHistBlob) > 0 {
				oldHist := model.DecodeHistBuckets(oldHistBlob)
				mergedHist = model.MergeHistBuckets(oldHist, d.hist)
			}
		} else {
			rounds = d.rounds
			unavail = d.unavailRounds
			sent = d.sentCount
			succ = d.successCount
			timeout = d.timeoutCount
			minMs = d.minMs
			maxMs = d.maxMs
			meanWSum = d.meanWSum
			meanWCnt = d.meanWCnt
			p95Sum = d.p95Sum
			p95Cnt = d.p95Cnt
			stdWSum = d.stddevWSum
		}
		if lastStatus == "" {
			if unavail == rounds && rounds > 0 {
				lastStatus = "icmp_unavailable"
			} else if sent > 0 && succ == 0 {
				lastStatus = "timeout"
			} else {
				lastStatus = "ok"
			}
		}
		if err := requireOneRow(upStmt.Exec(
			tid, d.bucketMs, rounds, unavail, sent, succ, timeout,
			minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum,
			encodeNetStatus(lastStatus), model.EncodeHistBuckets(mergedHist),
		)); err != nil {
			return err
		}
	}
	return nil
}

// IsNetRollupReady 检查指定源主机的网络 rollup.db 是否已就绪（历史回填完成或全新主机已标记就绪）。
func (m *MetricsStore) IsNetRollupReady(sourceHostID string) bool {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return false
	}
	return m.isNetRollupReady(sourceHostID)
}

// isNetRollupReady 检查指定主机的 rollup.db（或纯新主机内存 Rollup 缓冲）是否已就绪（B9：不触发强制刷盘）。
func (m *MetricsStore) isNetRollupReady(sourceHostID string) bool {
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	if _, ready := m.netRollupReadyCache.Load(rel); ready {
		if m.hasShard(rel) {
			return true
		}
		m.clearShardMetaCache(rel)
		return false
	}
	// 在首次读取和回填失效之间串行，防止旧的查询结果重新填入就绪缓存。
	lock := m.netWriteLock(sourceHostID)
	lock.Lock()
	defer lock.Unlock()
	if !m.hasShard(rel) {
		if hasMem, minTs := m.hasUnflushedNetRollupMem(sourceHostID); hasMem && !m.hasUnbackfilledRawBefore(sourceHostID, minTs) {
			return true
		}
		return false
	}
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return false
	}
	defer m.releaseDB(entry)
	if netRollupReady(entry.db) {
		m.netRollupReadyCache.Store(rel, struct{}{})
		return true
	}
	return false
}

func buildNetSampleFromRollupOpts(
	sourceHostID string,
	bucketMs int64,
	tidStr, targetHost, targetName, proto, family, routeMode, relayHostID, resolvedIP string,
	rounds, unavail, sent, succ, timeout int,
	minMs, meanWSum float64, meanWCnt int, maxMs, p95Sum float64, p95Cnt int, stdWSum float64,
	rawStatus any, histBlob []byte,
	needP50 bool,
) model.NetProbeSample {
	s := model.NetProbeSample{
		TimestampMs:  bucketMs,
		TargetID:     tidStr,
		SourceID:     sourceHostID,
		TargetHost:   targetHost,
		TargetName:   targetName,
		Protocol:     model.ProbeProtocol(proto),
		Family:       family,
		RouteMode:    model.ProbeRouteMode(routeMode),
		RelayHostID:  relayHostID,
		ResolvedIP:   resolvedIP,
		SentCount:    sent,
		SuccessCount: succ,
		TimeoutCount: timeout,
		MinMs:        minMs,
		MaxMs:        maxMs,
		DNSMs:        -1,
		TCPConnectMs: -1,
		TLSHandMs:    -1,
		RelayQueueMs: -1,
	}
	if rounds > 0 && unavail >= rounds {
		s.StatusCode = "icmp_unavailable"
	} else {
		s.StatusCode = decodeNetStatus(rawStatus)
		if sent > 0 {
			lost := sent - succ
			if lost < 0 {
				lost = 0
			}
			s.LossPct = math.Round(float64(lost)*10000.0/float64(sent)) / 100.0
			s.AvailPct = math.Round(float64(succ)*10000.0/float64(sent)) / 100.0
		}
	}
	if meanWCnt > 0 {
		s.MeanMs = math.Round((meanWSum/float64(meanWCnt))*100) / 100
		if stdWSum > 0 {
			s.StdDevMs = math.Round((stdWSum/float64(meanWCnt))*100) / 100
		}
	}
	if len(histBlob) > 0 {
		s.HistBuckets = model.DecodeHistBuckets(histBlob)
	}
	if len(s.HistBuckets) > 0 && succ > 0 {
		s.P95Ms = math.Round(model.QuantileFromHistClamped(s.HistBuckets, 0.95, s.MinMs, s.MaxMs)*100) / 100
	} else if p95Cnt > 0 {
		s.P95Ms = math.Round((p95Sum/float64(p95Cnt))*100) / 100
	}
	if s.P95Ms <= 0 && s.MeanMs > 0 {
		s.P95Ms = s.MeanMs
	}
	if s.MaxMs > 0 && s.P95Ms > s.MaxMs {
		s.P95Ms = s.MaxMs
	}
	if needP50 {
		s.P50Ms = model.ComputeSampleP50(&s)
	}
	return s
}

func rollupBucketSizeMs(table string) int64 {
	if table == "net_rollup_1h" {
		return netRollup1hMs
	}
	return netRollup5mMs
}

func alignRollupFromMs(fromMs int64, table string) int64 {
	sz := rollupBucketSizeMs(table)
	if fromMs <= 0 {
		return fromMs
	}
	return (fromMs / sz) * sz
}

type deferredNetSample struct {
	tid         int64
	sample      model.NetProbeSample
	histBlob    []byte
	histJSON    string
	isRollup    bool
	preHydrated bool
	p95Sum      float64
	p95Cnt      int
}

const shortRollupWindowMs int64 = 15 * 60 * 1000

func useRollupTimeIndex(table string, fromMs, toMs int64, hasTargetFilter bool) bool {
	return table == "net_rollup_5m" && !hasTargetFilter && toMs-fromMs < shortRollupWindowMs
}

type netDictInfo struct {
	targetID     string
	targetHostID string
	targetName   string
	protocol     model.ProbeProtocol
	family       string
	routeMode    model.ProbeRouteMode
	relayHostID  string
	resolvedIP   string
}

func loadNetDictFiltered(db *sql.DB, targetID, protocol, family, routeMode string) (map[int64]netDictInfo, error) {
	var qb strings.Builder
	qb.WriteString(`SELECT tid, target_id, target_host_id, target_name, protocol, family, route_mode, relay_host_id, resolved_ip FROM net_target_dict WHERE 1=1`)
	args := make([]any, 0, 4)
	if targetID != "" {
		qb.WriteString(` AND target_id = ?`)
		args = append(args, targetID)
	}
	if protocol != "" {
		qb.WriteString(` AND protocol = ?`)
		args = append(args, protocol)
	}
	if family != "" {
		qb.WriteString(` AND family = ?`)
		args = append(args, family)
	}
	if routeMode != "" {
		qb.WriteString(` AND route_mode = ?`)
		args = append(args, routeMode)
	}
	rows, err := db.Query(qb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]netDictInfo, 8)
	for rows.Next() {
		var tid int64
		var info netDictInfo
		var proto, rm string
		if err := rows.Scan(&tid, &info.targetID, &info.targetHostID, &info.targetName, &proto, &info.family, &rm, &info.relayHostID, &info.resolvedIP); err != nil {
			return nil, err
		}
		info.protocol = model.ProbeProtocol(proto)
		info.routeMode = model.ProbeRouteMode(rm)
		out[tid] = info
	}
	return out, rows.Err()
}

func loadNetDictByTIDs(db *sql.DB, tids []int64) (map[int64]netDictInfo, error) {
	out := make(map[int64]netDictInfo, len(tids))
	if len(tids) == 0 {
		return out, nil
	}
	const chunkSize = 250
	for start := 0; start < len(tids); start += chunkSize {
		end := start + chunkSize
		if end > len(tids) {
			end = len(tids)
		}
		chunk := tids[start:end]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		q := `SELECT tid, target_id, target_host_id, target_name, protocol, family, route_mode, relay_host_id, resolved_ip FROM net_target_dict WHERE tid IN (?` + strings.Repeat(",?", len(chunk)-1) + `)`
		rows, err := db.Query(q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var tid int64
			var info netDictInfo
			var proto, rm string
			if err := rows.Scan(&tid, &info.targetID, &info.targetHostID, &info.targetName, &proto, &info.family, &rm, &info.relayHostID, &info.resolvedIP); err != nil {
				_ = rows.Close()
				return nil, err
			}
			info.protocol = model.ProbeProtocol(proto)
			info.routeMode = model.ProbeRouteMode(rm)
			out[tid] = info
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func lookupNetDict(db *sql.DB, cache map[int64]netDictInfo, lastTID *int64, lastInfo *netDictInfo, hasLast *bool, tid int64) (netDictInfo, bool) {
	if *hasLast && *lastTID == tid {
		return *lastInfo, true
	}
	if info, ok := cache[tid]; ok {
		*lastTID = tid
		*lastInfo = info
		*hasLast = true
		return info, true
	}
	fetched, err := loadNetDictByTIDs(db, []int64{tid})
	if err != nil {
		return netDictInfo{}, false
	}
	info, ok := fetched[tid]
	if !ok {
		return netDictInfo{}, false
	}
	cache[tid] = info
	*lastTID = tid
	*lastInfo = info
	*hasLast = true
	return info, true
}

type sliceRun struct {
	pos int
	end int
}

type netShardSource struct {
	rel   string
	table string // "" 表示 net_raw_v2；否则为 net_rollup_5m / net_rollup_1h
}

type netSampleRef struct {
	tsMs      int64
	tid       int64
	sourceIdx int32 // <0 表示命中 v1Items[tid]
}

type netRefRunHeap struct {
	data []netSampleRef
	runs []sliceRun
}

func (h netRefRunHeap) Len() int { return len(h.runs) }
func (h netRefRunHeap) Less(i, j int) bool {
	a, b := h.data[h.runs[i].pos], h.data[h.runs[j].pos]
	if a.tsMs != b.tsMs {
		return a.tsMs < b.tsMs
	}
	return a.tid < b.tid
}
func (h netRefRunHeap) Swap(i, j int) { h.runs[i], h.runs[j] = h.runs[j], h.runs[i] }
func (h *netRefRunHeap) Push(x any)   { h.runs = append(h.runs, x.(sliceRun)) }
func (h *netRefRunHeap) Pop() any {
	n := len(h.runs)
	item := h.runs[n-1]
	h.runs = h.runs[:n-1]
	return item
}

func mergeNetSampleRefRuns(data []netSampleRef, runs []sliceRun) []netSampleRef {
	if len(runs) <= 1 {
		return data
	}
	out := make([]netSampleRef, 0, len(data))
	h := netRefRunHeap{data: data, runs: runs}
	heap.Init(&h)
	for len(h.runs) > 0 {
		top := &h.runs[0]
		out = append(out, data[top.pos])
		top.pos++
		if top.pos >= top.end {
			heap.Pop(&h)
		} else {
			heap.Fix(&h, 0)
		}
	}
	return out
}

type deferredRunHeap struct {
	data []deferredNetSample
	runs []sliceRun
}

func (h deferredRunHeap) Len() int { return len(h.runs) }
func (h deferredRunHeap) Less(i, j int) bool {
	a, b := h.data[h.runs[i].pos], h.data[h.runs[j].pos]
	if a.sample.TimestampMs != b.sample.TimestampMs {
		return a.sample.TimestampMs < b.sample.TimestampMs
	}
	return a.tid < b.tid
}
func (h deferredRunHeap) Swap(i, j int) { h.runs[i], h.runs[j] = h.runs[j], h.runs[i] }
func (h *deferredRunHeap) Push(x any)   { h.runs = append(h.runs, x.(sliceRun)) }
func (h *deferredRunHeap) Pop() any {
	n := len(h.runs)
	item := h.runs[n-1]
	h.runs = h.runs[:n-1]
	return item
}

func mergeDeferredRuns(data []deferredNetSample, runs []sliceRun) []deferredNetSample {
	if len(runs) <= 1 {
		return data
	}
	out := make([]deferredNetSample, 0, len(data))
	h := deferredRunHeap{data: data, runs: runs}
	heap.Init(&h)
	for len(h.runs) > 0 {
		top := &h.runs[0]
		out = append(out, data[top.pos])
		top.pos++
		if top.pos >= top.end {
			heap.Pop(&h)
		} else {
			heap.Fix(&h, 0)
		}
	}
	return out
}

type rollup5mRunHeap struct {
	data []NetRollup5mBucket
	runs []sliceRun
}

func (h rollup5mRunHeap) Len() int { return len(h.runs) }
func (h rollup5mRunHeap) Less(i, j int) bool {
	return h.data[h.runs[i].pos].BucketMs < h.data[h.runs[j].pos].BucketMs
}
func (h rollup5mRunHeap) Swap(i, j int) { h.runs[i], h.runs[j] = h.runs[j], h.runs[i] }
func (h *rollup5mRunHeap) Push(x any)   { h.runs = append(h.runs, x.(sliceRun)) }
func (h *rollup5mRunHeap) Pop() any {
	n := len(h.runs)
	item := h.runs[n-1]
	h.runs = h.runs[:n-1]
	return item
}

func mergeRollup5mRuns(data []NetRollup5mBucket, runs []sliceRun) []NetRollup5mBucket {
	if len(runs) <= 1 {
		return data
	}
	out := make([]NetRollup5mBucket, 0, len(data))
	h := rollup5mRunHeap{data: data, runs: runs}
	heap.Init(&h)
	for len(h.runs) > 0 {
		top := &h.runs[0]
		out = append(out, data[top.pos])
		top.pos++
		if top.pos >= top.end {
			heap.Pop(&h)
		} else {
			heap.Fix(&h, 0)
		}
	}
	return out
}

func appendDictFilterSQL(qb *strings.Builder, args []any, targetID, protocol, family, routeMode string) []any {
	if targetID != "" {
		qb.WriteString(` AND d.target_id = ?`)
		args = append(args, targetID)
	}
	if protocol != "" {
		qb.WriteString(` AND d.protocol = ?`)
		args = append(args, protocol)
	}
	if family != "" {
		qb.WriteString(` AND d.family = ?`)
		args = append(args, family)
	}
	if routeMode != "" {
		qb.WriteString(` AND d.route_mode = ?`)
		args = append(args, routeMode)
	}
	return args
}

func scanNetSampleRefRows(rows *sql.Rows, sourceIdx int32) ([]netSampleRef, error) {
	refs := make([]netSampleRef, 0, 256)
	var runs []sliceRun
	runStart := 0
	var prevTs int64
	for rows.Next() {
		var tid, tsMs int64
		if err := rows.Scan(&tid, &tsMs); err != nil {
			continue
		}
		if len(refs) > runStart && tsMs < prevTs {
			runs = append(runs, sliceRun{pos: runStart, end: len(refs)})
			runStart = len(refs)
		}
		refs = append(refs, netSampleRef{tsMs: tsMs, tid: tid, sourceIdx: sourceIdx})
		prevTs = tsMs
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(runs) > 0 && len(refs) > runStart {
		runs = append(runs, sliceRun{pos: runStart, end: len(refs)})
		return mergeNetSampleRefRuns(refs, runs), nil
	}
	return refs, nil
}

func (d *deferredNetSample) hydrate() model.NetProbeSample {
	if d.preHydrated {
		return d.sample
	}
	s := d.sample
	if d.isRollup {
		if len(d.histBlob) > 0 {
			s.HistBuckets = model.DecodeHistBuckets(d.histBlob)
		}
		if len(s.HistBuckets) > 0 && s.SuccessCount > 0 {
			s.P95Ms = math.Round(model.QuantileFromHistClamped(s.HistBuckets, 0.95, s.MinMs, s.MaxMs)*100) / 100
		} else if d.p95Cnt > 0 {
			s.P95Ms = math.Round((d.p95Sum/float64(d.p95Cnt))*100) / 100
		}
		if s.P95Ms <= 0 && s.MeanMs > 0 {
			s.P95Ms = s.MeanMs
		}
		if s.MaxMs > 0 && s.P95Ms > s.MaxMs {
			s.P95Ms = s.MaxMs
		}
		s.P50Ms = model.ComputeSampleP50(&s)
		return s
	}
	if len(s.RawSamplesBlob) > 0 {
		s.RawSamplesMs = model.DecodeRawSamplesMs(s.RawSamplesBlob)
	}
	if len(d.histBlob) > 0 {
		s.HistBuckets = model.DecodeHistBuckets(d.histBlob)
	} else if d.histJSON != "" {
		_ = json.Unmarshal([]byte(d.histJSON), &s.HistBuckets)
	} else if len(s.RawSamplesMs) > 0 {
		s.HistBuckets = model.BuildHistBuckets(s.RawSamplesMs)
	}
	s.P50Ms = model.ComputeSampleP50(&s)
	return s
}

func buildDeferredRollupSample(
	sourceHostID string,
	bucketMs int64,
	tidStr, targetHost, targetName, proto, family, routeMode, relayHostID, resolvedIP string,
	rounds, unavail, sent, succ, timeout int,
	minMs, meanWSum float64, meanWCnt int, maxMs, p95Sum float64, p95Cnt int, stdWSum float64,
	rawStatus any, histBlob []byte,
) deferredNetSample {
	s := model.NetProbeSample{
		TimestampMs:  bucketMs,
		TargetID:     tidStr,
		SourceID:     sourceHostID,
		TargetHost:   targetHost,
		TargetName:   targetName,
		Protocol:     model.ProbeProtocol(proto),
		Family:       family,
		RouteMode:    model.ProbeRouteMode(routeMode),
		RelayHostID:  relayHostID,
		ResolvedIP:   resolvedIP,
		SentCount:    sent,
		SuccessCount: succ,
		TimeoutCount: timeout,
		MinMs:        minMs,
		MaxMs:        maxMs,
		DNSMs:        -1,
		TCPConnectMs: -1,
		TLSHandMs:    -1,
		RelayQueueMs: -1,
	}
	if rounds > 0 && unavail >= rounds {
		s.StatusCode = "icmp_unavailable"
	} else {
		s.StatusCode = decodeNetStatus(rawStatus)
		if sent > 0 {
			lost := sent - succ
			if lost < 0 {
				lost = 0
			}
			s.LossPct = math.Round(float64(lost)*10000.0/float64(sent)) / 100.0
			s.AvailPct = math.Round(float64(succ)*10000.0/float64(sent)) / 100.0
		}
	}
	if meanWCnt > 0 {
		s.MeanMs = math.Round((meanWSum/float64(meanWCnt))*100) / 100
		if stdWSum > 0 {
			s.StdDevMs = math.Round((stdWSum/float64(meanWCnt))*100) / 100
		}
	}
	return deferredNetSample{
		sample:   s,
		histBlob: histBlob,
		isRollup: true,
		p95Sum:   p95Sum,
		p95Cnt:   p95Cnt,
	}
}

func downsampleDeferredNetSamples(in []deferredNetSample, maxPoints int) []model.NetProbeSample {
	if len(in) == 0 {
		return nil
	}
	if maxPoints > 0 && len(in) > maxPoints {
		step := float64(len(in)) / float64(maxPoints)
		res := make([]model.NetProbeSample, maxPoints)
		for i := 0; i < maxPoints; i++ {
			res[i] = in[int(float64(i)*step)].hydrate()
		}
		return res
	}
	res := make([]model.NetProbeSample, len(in))
	for i := range in {
		res[i] = in[i].hydrate()
	}
	return res
}

func (m *MetricsStore) queryNetRollupKeys(
	sourceHostID, table string,
	sourceIdx int32,
	targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
) ([]netSampleRef, error) {
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	if !m.hasShard(rel) {
		return nil, nil
	}
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return nil, err
	}
	defer m.releaseDB(entry)

	var qb strings.Builder
	qb.WriteString(`SELECT r.tid, r.bucket_ms FROM `)
	if useRollupTimeIndex(table, fromMs, toMs, targetID != "") {
		qb.WriteString(table + ` r JOIN net_target_dict d ON d.tid = r.tid`)
	} else {
		qb.WriteString(`net_target_dict d CROSS JOIN ` + table + ` r ON r.tid = d.tid`)
	}
	qb.WriteString(` WHERE r.bucket_ms >= ? AND r.bucket_ms <= ?`)
	args := make([]any, 0, 6)
	args = append(args, alignRollupFromMs(fromMs, table), toMs)
	args = appendDictFilterSQL(&qb, args, targetID, protocol, family, routeMode)
	rows, err := entry.db.Query(qb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNetSampleRefRows(rows, sourceIdx)
}

func queryNetRawDayV2Keys(
	db *sql.DB,
	sourceIdx int32,
	targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
) ([]netSampleRef, error) {
	var qb strings.Builder
	qb.WriteString(`SELECT r.tid, r.ts_ms FROM net_target_dict d CROSS JOIN net_raw_v2 r ON r.tid = d.tid WHERE r.ts_ms >= ? AND r.ts_ms <= ?`)
	args := make([]any, 0, 6)
	args = append(args, fromMs, toMs)
	args = appendDictFilterSQL(&qb, args, targetID, protocol, family, routeMode)
	rows, err := db.Query(qb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNetSampleRefRows(rows, sourceIdx)
}

func (m *MetricsStore) queryNetRollupSeriesDeferredMerged(
	sourceHostID, table, targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
) ([]deferredNetSample, error) {
	if err := m.ensureNetRollupRecovered(sourceHostID); err != nil {
		return nil, err
	}
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	for attempt := 0; attempt < 4; attempt++ {
		gen0, hasMem, deltas := m.snapshotNetRollupDeltas(sourceHostID, table, targetID, nil, protocol, family, routeMode, false, fromMs, toMs)
		if !hasMem || len(deltas) == 0 {
			res, err := m.queryNetRollupSeriesDeferred(sourceHostID, table, targetID, protocol, family, routeMode, fromMs, toMs)
			if err != nil || !hasMem || attempt == 3 || m.netCommitGen(sourceHostID) == gen0 {
				return res, err
			}
			continue
		}
		var out []deferredNetSample
		if m.hasShard(rel) {
			entry, err := m.acquireDB(rel, "", false)
			if err != nil {
				return nil, err
			}
			dictMap, derr := loadNetDictFiltered(entry.db, targetID, protocol, family, routeMode)
			if derr == nil && len(dictMap) > 0 {
				var qb strings.Builder
				qb.WriteString(`SELECT r.tid, r.bucket_ms,
					r.rounds, r.unavail_rounds, r.sent_count, r.success_count, r.timeout_count,
					r.min_ms, r.mean_w_sum, r.mean_w_cnt, r.max_ms, r.p95_sum, r.p95_cnt, r.stddev_w_sum, r.last_status, r.hist_blob
					FROM `)
				if useRollupTimeIndex(table, fromMs, toMs, targetID != "") {
					qb.WriteString(table + ` r JOIN net_target_dict d ON d.tid = r.tid`)
				} else {
					qb.WriteString(`net_target_dict d CROSS JOIN ` + table + ` r ON r.tid = d.tid`)
				}
				qb.WriteString(` WHERE r.bucket_ms >= ? AND r.bucket_ms <= ?`)
				args := make([]any, 0, 6)
				args = append(args, alignRollupFromMs(fromMs, table), toMs)
				args = appendDictFilterSQL(&qb, args, targetID, protocol, family, routeMode)
				rows, qerr := entry.db.Query(qb.String(), args...)
				if qerr != nil {
					m.releaseDB(entry)
					return nil, qerr
				}
				var lastTID int64
				var lastInfo netDictInfo
				var hasLast bool
				for rows.Next() {
					var tid, bucketMs int64
					var rounds, unavail, sent, succ, timeout, meanWCnt, p95Cnt int
					var minMs, meanWSum, maxMs, p95Sum, stdWSum float64
					var rawStatus any
					var histBlob []byte
					if rows.Scan(
						&tid, &bucketMs,
						&rounds, &unavail, &sent, &succ, &timeout,
						&minMs, &meanWSum, &meanWCnt, &maxMs, &p95Sum, &p95Cnt, &stdWSum, &rawStatus, &histBlob,
					) != nil {
						continue
					}
					info, ok := lookupNetDict(entry.db, dictMap, &lastTID, &lastInfo, &hasLast, tid)
					if !ok {
						continue
					}
					k := rollupBucketKey{
						netTargetKey: netTargetKey{
							targetID:    info.targetID,
							protocol:    string(info.protocol),
							family:      info.family,
							routeMode:   string(info.routeMode),
							relayHostID: info.relayHostID,
						},
						bucketMs: bucketMs,
					}
					if md, hit := deltas[k]; hit {
						merged := makeDeltaFromDiskRollup(
							bucketMs, info.targetID, info.targetHostID, info.targetName,
							string(info.protocol), info.family, string(info.routeMode), info.relayHostID, info.resolvedIP,
							rounds, unavail, sent, succ, timeout,
							minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum, rawStatus, histBlob,
						)
						mergeNetRollupDeltaInto(&merged, md)
						delete(deltas, k)
						ds := buildDeferredFromRollupDelta(sourceHostID, &merged)
						ds.tid = tid
						out = append(out, ds)
					} else {
						ds := buildDeferredRollupSample(
							sourceHostID, bucketMs, info.targetID, info.targetHostID, info.targetName,
							string(info.protocol), info.family, string(info.routeMode), info.relayHostID, info.resolvedIP,
							rounds, unavail, sent, succ, timeout,
							minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum, rawStatus, histBlob,
						)
						ds.tid = tid
						out = append(out, ds)
					}
				}
				_ = rows.Close()
			}
			m.releaseDB(entry)
			if derr != nil {
				return nil, derr
			}
		}
		if attempt < 3 && m.netCommitGen(sourceHostID) != gen0 {
			continue
		}
		for _, md := range deltas {
			out = append(out, buildDeferredFromRollupDelta(sourceHostID, md))
		}
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].sample.TimestampMs != out[j].sample.TimestampMs {
				return out[i].sample.TimestampMs < out[j].sample.TimestampMs
			}
			return out[i].tid < out[j].tid
		})
		return out, nil
	}
	return m.queryNetRollupSeriesDeferred(sourceHostID, table, targetID, protocol, family, routeMode, fromMs, toMs)
}

func (m *MetricsStore) queryNetRollupSeriesDeferred(
	sourceHostID, table, targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
) ([]deferredNetSample, error) {
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	if !m.hasShard(rel) {
		return nil, nil
	}
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return nil, err
	}
	defer m.releaseDB(entry)

	dictMap, err := loadNetDictFiltered(entry.db, targetID, protocol, family, routeMode)
	if err != nil {
		return nil, err
	}
	if len(dictMap) == 0 {
		return nil, nil
	}

	var qb strings.Builder
	qb.WriteString(`SELECT r.tid, r.bucket_ms,
		r.rounds, r.unavail_rounds, r.sent_count, r.success_count, r.timeout_count,
		r.min_ms, r.mean_w_sum, r.mean_w_cnt, r.max_ms, r.p95_sum, r.p95_cnt, r.stddev_w_sum, r.last_status, r.hist_blob
		FROM `)
	if useRollupTimeIndex(table, fromMs, toMs, targetID != "") {
		qb.WriteString(table + ` r JOIN net_target_dict d ON d.tid = r.tid`)
	} else {
		qb.WriteString(`net_target_dict d CROSS JOIN ` + table + ` r ON r.tid = d.tid`)
	}
	qb.WriteString(` WHERE r.bucket_ms >= ? AND r.bucket_ms <= ?`)
	args := make([]any, 0, 6)
	args = append(args, alignRollupFromMs(fromMs, table), toMs)
	args = appendDictFilterSQL(&qb, args, targetID, protocol, family, routeMode)
	rows, err := entry.db.Query(qb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []deferredNetSample
	var runs []sliceRun
	runStart := 0
	var prevTs, lastTID int64
	var lastInfo netDictInfo
	var hasLast bool
	for rows.Next() {
		var tid, bucketMs int64
		var rounds, unavail, sent, succ, timeout, meanWCnt, p95Cnt int
		var minMs, meanWSum, maxMs, p95Sum, stdWSum float64
		var rawStatus any
		var histBlob []byte
		if rows.Scan(
			&tid, &bucketMs,
			&rounds, &unavail, &sent, &succ, &timeout,
			&minMs, &meanWSum, &meanWCnt, &maxMs, &p95Sum, &p95Cnt, &stdWSum, &rawStatus, &histBlob,
		) == nil {
			info, ok := lookupNetDict(entry.db, dictMap, &lastTID, &lastInfo, &hasLast, tid)
			if !ok {
				continue
			}
			if len(out) > runStart && bucketMs < prevTs {
				runs = append(runs, sliceRun{pos: runStart, end: len(out)})
				runStart = len(out)
			}
			ds := buildDeferredRollupSample(
				sourceHostID, bucketMs, info.targetID, info.targetHostID, info.targetName,
				string(info.protocol), info.family, string(info.routeMode), info.relayHostID, info.resolvedIP,
				rounds, unavail, sent, succ, timeout,
				minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum, rawStatus, histBlob,
			)
			ds.tid = tid
			out = append(out, ds)
			prevTs = bucketMs
		}
	}
	if len(runs) > 0 && len(out) > runStart {
		runs = append(runs, sliceRun{pos: runStart, end: len(out)})
		return mergeDeferredRuns(out, runs), nil
	}
	return out, nil
}

// DownsampleNetSamples 对按时间升序排列的网络探测样本做等步长抽稀。
func DownsampleNetSamples(out []model.NetProbeSample, maxPoints int) []model.NetProbeSample {
	return downsampleNetSamples(out, maxPoints)
}

func downsampleNetSamples(out []model.NetProbeSample, maxPoints int) []model.NetProbeSample {
	if len(out) <= maxPoints || maxPoints <= 0 {
		return out
	}
	step := float64(len(out)) / float64(maxPoints)
	res := make([]model.NetProbeSample, 0, maxPoints)
	for i := 0; i < maxPoints; i++ {
		res = append(res, out[int(float64(i)*step)])
	}
	return res
}

func dayBoundsMs(day string, fromMs, toMs int64) (int64, int64) {
	t, err := time.Parse("20060102", day)
	if err != nil {
		return fromMs, toMs
	}
	lo := t.UTC().UnixMilli()
	hi := t.UTC().Add(24*time.Hour).UnixMilli() - 1
	if lo < fromMs {
		lo = fromMs
	}
	if hi > toMs {
		hi = toMs
	}
	return lo, hi
}

// QueryNetProbeSeries 根据时间跨度与分片存活情况自动冷热分层执行两阶段查询：
// 阶段一仅扫描轻量 (tid, ts_ms/bucket_ms) 主键（不读取 raw_blob / hist_blob 与宽列），完成等步长抽稀选出 <= maxPoints 行；
// 阶段二仅对命中的 <= maxPoints 个主键按分片批量回填完整列与 BLOB 并 hydrate（省去绝大部分 IO、列扫描与内存分配）。
func (m *MetricsStore) QueryNetProbeSeries(sourceHostID, targetID string, protocol, family, routeMode string, fromMs, toMs int64, maxPoints int) ([]model.NetProbeSample, error) {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return nil, err
	}
	if maxPoints <= 0 {
		maxPoints = 1000
	}
	isDiag := strings.HasPrefix(targetID, "diag_")
	spanMs := toMs - fromMs
	rollupRel := filepath.Join("network", sourceHostID, "rollup.db")

	var sources []netShardSource
	addSource := func(rel, table string) int32 {
		sources = append(sources, netShardSource{rel: rel, table: table})
		return int32(len(sources) - 1)
	}
	var v1Items []deferredNetSample
	var refs []netSampleRef

	if !isDiag && spanMs > 48*3600*1000 && m.isNetRollupReady(sourceHostID) {
		if err := m.ensureNetRollupRecovered(sourceHostID); err != nil {
			return nil, err
		}
		table := "net_rollup_5m"
		if spanMs > 30*24*3600*1000 {
			table = "net_rollup_1h"
		}
		// 若存在未落盘内存 raw/rollup 增量，走快照校验合并路径保证 read-your-own-writes；否则零开销走两阶段主键延迟回填
		if hasMem, _ := m.hasUnflushedNetRollupMem(sourceHostID); hasMem {
			res, err := m.queryNetRollupSeriesDeferredMerged(sourceHostID, table, targetID, protocol, family, routeMode, fromMs, toMs)
			if err == nil {
				if len(res) == 0 && table == "net_rollup_5m" {
					if res1h, err1h := m.queryNetRollupSeriesDeferredMerged(sourceHostID, "net_rollup_1h", targetID, protocol, family, routeMode, fromMs, toMs); err1h == nil && len(res1h) > 0 {
						return downsampleDeferredNetSamples(res1h, maxPoints), nil
					}
				}
				return downsampleDeferredNetSamples(res, maxPoints), nil
			}
		} else {
			srcIdx := addSource(rollupRel, table)
			if res, err := m.queryNetRollupKeys(sourceHostID, table, srcIdx, targetID, protocol, family, routeMode, fromMs, toMs); err == nil {
				if len(res) == 0 && table == "net_rollup_5m" {
					src1h := addSource(rollupRel, "net_rollup_1h")
					if res1h, err1h := m.queryNetRollupKeys(sourceHostID, "net_rollup_1h", src1h, targetID, protocol, family, routeMode, fromMs, toMs); err1h == nil && len(res1h) > 0 {
						return m.selectAndHydrateNetRefs(sourceHostID, sources, v1Items, res1h, maxPoints)
					}
				}
				return m.selectAndHydrateNetRefs(sourceHostID, sources, v1Items, res, maxPoints)
			}
		}
	}

	memRaw, memByKey, memDays, minMemTs, maxMemTs := m.snapshotNetRawFiltered(sourceHostID, targetID, nil, protocol, family, routeMode, false, fromMs, toMs)
	days := enumerateUTCDays(fromMs, toMs)
	rollupExists := false
	if !isDiag {
		rollupExists = m.hasShard(rollupRel)
	}
	rollup5mIdx := int32(-1)
	rollup1hIdx := int32(-1)
	for _, day := range days {
		rel := filepath.Join("network", sourceHostID, "raw_"+day+".db")
		if !m.hasShard(rel) {
			if _, hasMemDay := memDays[day]; !hasMemDay && rollupExists {
				lo, hi := dayBoundsMs(day, fromMs, toMs)
				if lo <= hi {
					if rollup5mIdx < 0 {
						if err := m.ensureNetRollupRecovered(sourceHostID); err != nil {
							return nil, err
						}
						rollup5mIdx = addSource(rollupRel, "net_rollup_5m")
					}
					fallback, ferr := m.queryNetRollupKeys(sourceHostID, "net_rollup_5m", rollup5mIdx, targetID, protocol, family, routeMode, lo, hi)
					if ferr == nil && len(fallback) == 0 {
						if rollup1hIdx < 0 {
							rollup1hIdx = addSource(rollupRel, "net_rollup_1h")
						}
						fallback, ferr = m.queryNetRollupKeys(sourceHostID, "net_rollup_1h", rollup1hIdx, targetID, protocol, family, routeMode, lo, hi)
					}
					if ferr == nil && len(fallback) > 0 {
						refs = append(refs, fallback...)
					}
				}
			}
			continue
		}
		entry, err := m.acquireDB(rel, "", false)
		if err != nil {
			continue
		}
		schema := detectNetRawSchema(entry)
		if schema == netSchemaV2 {
			srcIdx := addSource(rel, "")
			dayRefs, qerr := queryNetRawDayV2Keys(entry.db, srcIdx, targetID, protocol, family, routeMode, fromMs, toMs)
			m.releaseDB(entry)
			if qerr == nil && len(dayRefs) > 0 {
				if len(refs) == 0 {
					refs = dayRefs
				} else {
					refs = append(refs, dayRefs...)
				}
			}
			continue
		}
		dayV1, qerr := queryNetRawDayV1Deferred(entry.db, sourceHostID, targetID, protocol, family, routeMode, fromMs, toMs)
		m.releaseDB(entry)
		if qerr == nil && len(dayV1) > 0 {
			baseIdx := len(v1Items)
			v1Items = append(v1Items, dayV1...)
			for i := range dayV1 {
				refs = append(refs, netSampleRef{
					tsMs:      dayV1[i].sample.TimestampMs,
					tid:       int64(baseIdx + i),
					sourceIdx: -1,
				})
			}
		}
	}
	if len(memRaw) > 0 {
		var merr error
		v1Items, refs, merr = m.mergeNetRawIntoRefs(sourceHostID, sources, v1Items, refs, memRaw, memByKey, minMemTs, maxMemTs)
		if merr != nil {
			return nil, merr
		}
	}
	return m.selectAndHydrateNetRefs(sourceHostID, sources, v1Items, refs, maxPoints)
}

func (m *MetricsStore) selectAndHydrateNetRefs(
	sourceHostID string,
	sources []netShardSource,
	v1Items []deferredNetSample,
	refs []netSampleRef,
	maxPoints int,
) ([]model.NetProbeSample, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	selected := refs
	if maxPoints > 0 && len(refs) > maxPoints {
		step := float64(len(refs)) / float64(maxPoints)
		selected = make([]netSampleRef, maxPoints)
		for i := 0; i < maxPoints; i++ {
			selected[i] = refs[int(float64(i)*step)]
		}
	}

	res := make([]model.NetProbeSample, len(selected))
	filled := make([]bool, len(selected))
	filledCnt := 0

	type outSlot struct {
		first int
		extra []int
	}
	type tidBatch struct {
		tid    int64
		tsList []int64
		slots  map[int64]outSlot
		sorted bool
		prevTs int64
	}
	type sourceBatch struct {
		byTID map[int64]*tidBatch
		tids  []int64
	}
	batches := make([]*sourceBatch, len(sources))

	for i, ref := range selected {
		if ref.sourceIdx < 0 {
			res[i] = v1Items[ref.tid].hydrate()
			filled[i] = true
			filledCnt++
			continue
		}
		sb := batches[ref.sourceIdx]
		if sb == nil {
			sb = &sourceBatch{byTID: make(map[int64]*tidBatch, 2)}
			batches[ref.sourceIdx] = sb
		}
		tb := sb.byTID[ref.tid]
		if tb == nil {
			tb = &tidBatch{
				tid:    ref.tid,
				tsList: make([]int64, 0, len(selected)),
				slots:  make(map[int64]outSlot, len(selected)),
				sorted: true,
			}
			sb.byTID[ref.tid] = tb
			sb.tids = append(sb.tids, ref.tid)
		}
		if slot, dup := tb.slots[ref.tsMs]; dup {
			slot.extra = append(slot.extra, i)
			tb.slots[ref.tsMs] = slot
		} else {
			if len(tb.tsList) > 0 && ref.tsMs < tb.prevTs {
				tb.sorted = false
			}
			tb.tsList = append(tb.tsList, ref.tsMs)
			tb.prevTs = ref.tsMs
			tb.slots[ref.tsMs] = outSlot{first: i}
		}
	}

	assignSlot := func(slot outSlot, sample model.NetProbeSample) {
		res[slot.first] = sample
		if !filled[slot.first] {
			filled[slot.first] = true
			filledCnt++
		}
		for _, idx := range slot.extra {
			res[idx] = sample
			if !filled[idx] {
				filled[idx] = true
				filledCnt++
			}
		}
	}

	const chunkSize = 250
	for srcIdx, sb := range batches {
		if sb == nil || len(sb.tids) == 0 {
			continue
		}
		src := sources[srcIdx]
		entry, err := m.acquireDB(src.rel, "", false)
		if err != nil {
			continue
		}
		dictMap, derr := loadNetDictByTIDs(entry.db, sb.tids)
		if derr != nil {
			m.releaseDB(entry)
			continue
		}
		for _, tid := range sb.tids {
			info, ok := dictMap[tid]
			if !ok {
				continue
			}
			tb := sb.byTID[tid]
			if !tb.sorted {
				sort.Slice(tb.tsList, func(i, j int) bool { return tb.tsList[i] < tb.tsList[j] })
			}
			for start := 0; start < len(tb.tsList); start += chunkSize {
				end := start + chunkSize
				if end > len(tb.tsList) {
					end = len(tb.tsList)
				}
				chunk := tb.tsList[start:end]
				args := make([]any, 1+len(chunk))
				args[0] = tid
				for i, ts := range chunk {
					args[1+i] = ts
				}
				inPlaceholders := `?` + strings.Repeat(",?", len(chunk)-1)
				if src.table == "" {
					q := `SELECT ts_ms, sent_count, success_count, timeout_count, reconnects, loss_pct, avail_pct, status_code,
						min_ms, mean_ms, max_ms, p95_ms, stddev_ms, m2,
						COALESCE(dns_ms, -1), COALESCE(tcp_ms, -1), COALESCE(tls_ms, -1), COALESCE(relay_q_ms, -1),
						carrier_warm, raw_blob, hist_blob
						FROM net_raw_v2 WHERE tid = ? AND ts_ms IN (` + inPlaceholders + `)`
					rows, qerr := entry.db.Query(q, args...)
					if qerr != nil {
						continue
					}
					for rows.Next() {
						var s model.NetProbeSample
						var rawStatus any
						var cw int
						var histBlob []byte
						if rows.Scan(
							&s.TimestampMs,
							&s.SentCount, &s.SuccessCount, &s.TimeoutCount, &s.Reconnects, &s.LossPct, &s.AvailPct, &rawStatus,
							&s.MinMs, &s.MeanMs, &s.MaxMs, &s.P95Ms, &s.StdDevMs, &s.M2,
							&s.DNSMs, &s.TCPConnectMs, &s.TLSHandMs, &s.RelayQueueMs,
							&cw, &s.RawSamplesBlob, &histBlob,
						) == nil {
							s.SourceID = sourceHostID
							s.TargetID = info.targetID
							s.TargetHost = info.targetHostID
							s.TargetName = info.targetName
							s.Protocol = info.protocol
							s.Family = info.family
							s.RouteMode = info.routeMode
							s.RelayHostID = info.relayHostID
							s.ResolvedIP = info.resolvedIP
							s.StatusCode = decodeNetStatus(rawStatus)
							s.CarrierWarm = cw == 1
							ds := deferredNetSample{sample: s, histBlob: histBlob}
							if slot, exists := tb.slots[s.TimestampMs]; exists {
								assignSlot(slot, ds.hydrate())
							}
						}
					}
					_ = rows.Close()
				} else {
					q := `SELECT bucket_ms, rounds, unavail_rounds, sent_count, success_count, timeout_count,
						min_ms, mean_w_sum, mean_w_cnt, max_ms, p95_sum, p95_cnt, stddev_w_sum, last_status, hist_blob
						FROM ` + src.table + ` WHERE tid = ? AND bucket_ms IN (` + inPlaceholders + `)`
					rows, qerr := entry.db.Query(q, args...)
					if qerr != nil {
						continue
					}
					for rows.Next() {
						var bucketMs int64
						var rounds, unavail, sent, succ, timeout, meanWCnt, p95Cnt int
						var minMs, meanWSum, maxMs, p95Sum, stdWSum float64
						var rawStatus any
						var histBlob []byte
						if rows.Scan(
							&bucketMs, &rounds, &unavail, &sent, &succ, &timeout,
							&minMs, &meanWSum, &meanWCnt, &maxMs, &p95Sum, &p95Cnt, &stdWSum, &rawStatus, &histBlob,
						) == nil {
							ds := buildDeferredRollupSample(
								sourceHostID, bucketMs, info.targetID, info.targetHostID, info.targetName,
								string(info.protocol), info.family, string(info.routeMode), info.relayHostID, info.resolvedIP,
								rounds, unavail, sent, succ, timeout,
								minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum, rawStatus, histBlob,
							)
							if slot, exists := tb.slots[bucketMs]; exists {
								assignSlot(slot, ds.hydrate())
							}
						}
					}
					_ = rows.Close()
				}
			}
		}
		m.releaseDB(entry)
	}

	if filledCnt == len(res) {
		return res, nil
	}
	if filledCnt == 0 {
		return nil, nil
	}
	compact := make([]model.NetProbeSample, 0, filledCnt)
	for i, ok := range filled {
		if ok {
			compact = append(compact, res[i])
		}
	}
	return compact, nil
}

// QueryNetProbeSeriesFull 返回降采样前的全量网络探测序列（供权威 incidents 检测在抽稀前执行）。
// - spanMs > 48h（且非 diag_*）：自动读 net_rollup_5m（≤30d）或 net_rollup_1h（>30d），完整保留直方图与分位；
// - spanMs ≤ 48h：读高频 raw_YYYYMMDD.db（自动兼容 V1/V2），若超期日分片已回收则自动回退 rollup.db 补齐。
func (m *MetricsStore) QueryNetProbeSeriesFull(sourceHostID, targetID string, protocol, family, routeMode string, fromMs, toMs int64) ([]model.NetProbeSample, error) {
	deferred, err := m.queryNetProbeSeriesDeferred(sourceHostID, targetID, protocol, family, routeMode, fromMs, toMs)
	if err != nil {
		return nil, err
	}
	return downsampleDeferredNetSamples(deferred, 0), nil
}

func (m *MetricsStore) queryNetProbeSeriesDeferred(sourceHostID, targetID string, protocol, family, routeMode string, fromMs, toMs int64) ([]deferredNetSample, error) {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return nil, err
	}
	isDiag := strings.HasPrefix(targetID, "diag_")
	spanMs := toMs - fromMs

	if !isDiag && spanMs > 48*3600*1000 && m.isNetRollupReady(sourceHostID) {
		table := "net_rollup_5m"
		if spanMs > 30*24*3600*1000 {
			table = "net_rollup_1h"
		}
		if res, err := m.queryNetRollupSeriesDeferredMerged(sourceHostID, table, targetID, protocol, family, routeMode, fromMs, toMs); err == nil {
			if len(res) == 0 && table == "net_rollup_5m" {
				if res1h, err1h := m.queryNetRollupSeriesDeferredMerged(sourceHostID, "net_rollup_1h", targetID, protocol, family, routeMode, fromMs, toMs); err1h == nil && len(res1h) > 0 {
					return res1h, nil
				}
			}
			return res, nil
		}
	}

	memRaw, memByKey, memDays, minMemTs, maxMemTs := m.snapshotNetRawFiltered(sourceHostID, targetID, nil, protocol, family, routeMode, false, fromMs, toMs)
	days := enumerateUTCDays(fromMs, toMs)
	var out []deferredNetSample
	rollupExists := false
	if !isDiag {
		rollupExists = m.hasShard(filepath.Join("network", sourceHostID, "rollup.db"))
	}

	for _, day := range days {
		rel := filepath.Join("network", sourceHostID, "raw_"+day+".db")
		if !m.hasShard(rel) {
			// 该天原始分片已被冷热分层回收或不存在：自动回退 rollup.db（先 5m 后 1h）
			if _, hasMemDay := memDays[day]; !hasMemDay && rollupExists {
				lo, hi := dayBoundsMs(day, fromMs, toMs)
				if lo <= hi {
					fallback, ferr := m.queryNetRollupSeriesDeferred(sourceHostID, "net_rollup_5m", targetID, protocol, family, routeMode, lo, hi)
					if ferr == nil && len(fallback) == 0 {
						fallback, ferr = m.queryNetRollupSeriesDeferred(sourceHostID, "net_rollup_1h", targetID, protocol, family, routeMode, lo, hi)
					}
					if ferr == nil && len(fallback) > 0 {
						out = append(out, fallback...)
					}
				}
			}
			continue
		}
		daySamples, err := m.queryNetRawDayDeferred(rel, sourceHostID, targetID, protocol, family, routeMode, fromMs, toMs)
		if err != nil {
			continue
		}
		out = append(out, daySamples...)
	}
	if len(memRaw) > 0 {
		out = mergeNetRawIntoDeferred(sourceHostID, out, memRaw, memByKey, minMemTs, maxMemTs)
	}
	return out, nil
}

// NetRollup5mBucket 表示单目标单 5 分钟 Rollup 桶的轻量标量投影（供 24h 去污染稳健基线与跨窗异常起始回溯使用）。
type NetRollup5mBucket struct {
	BucketMs     int64
	TargetID     string
	Protocol     model.ProbeProtocol
	Family       string
	RouteMode    model.ProbeRouteMode
	RelayHostID  string
	Rounds       int
	SentCount    int
	SuccessCount int
	LossPct      float64
	StatusCode   string
	MinMs        float64
	MeanMs       float64
	P50Ms        float64
	P95Ms        float64
	MaxMs        float64
	StdDevMs     float64
}

// QueryHostNetRollup5m 一次性读取指定源主机在 [fromMs, toMs] 内的全部直连 net_rollup_5m 桶（按 bucket_ms 升序），
// 实时叠加内存 rollup delta 与 pending/flushing raw 样本（B9/B11：不触发强制刷盘），跳过 diag_*、relay 与全不可用桶。
func (m *MetricsStore) QueryHostNetRollup5m(sourceHostID string, targetIDs []string, fromMs, toMs int64) ([]NetRollup5mBucket, error) {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return nil, err
	}
	if toMs <= fromMs {
		return nil, nil
	}
	if err := m.ensureNetRollupRecovered(sourceHostID); err != nil {
		return nil, err
	}
	rel := filepath.Join("network", sourceHostID, "rollup.db")

	for attempt := 0; attempt < 4; attempt++ {
		gen0, hasMem, deltas := m.snapshotNetRollupDeltas(sourceHostID, "net_rollup_5m", "", targetIDs, "", "", "", true, fromMs, toMs)
		var out []NetRollup5mBucket
		var runs []sliceRun
		runStart := 0
		var prevTs int64
		hasDeltas := len(deltas) > 0
		shortWin := useRollupTimeIndex("net_rollup_5m", fromMs, toMs, len(targetIDs) > 0)

		if m.hasShard(rel) {
			entry, err := m.acquireDB(rel, "", false)
			if err != nil {
				return nil, err
			}
			var qb strings.Builder
			qb.WriteString(`SELECT r.bucket_ms, d.target_id, d.protocol, d.family, d.route_mode, d.relay_host_id,
				r.rounds, r.unavail_rounds, r.sent_count, r.success_count,
				r.min_ms, r.mean_w_sum, r.mean_w_cnt, r.max_ms, r.p95_sum, r.p95_cnt, r.stddev_w_sum, r.last_status, r.hist_blob
				FROM `)
			if shortWin {
				qb.WriteString(`net_rollup_5m r JOIN net_target_dict d ON d.tid = r.tid`)
			} else {
				qb.WriteString(`net_target_dict d CROSS JOIN net_rollup_5m r ON r.tid = d.tid`)
			}
			qb.WriteString(`
				WHERE r.bucket_ms >= ? AND r.bucket_ms <= ?
				  AND d.target_id NOT LIKE 'diag_%' AND d.route_mode != 'relay' AND d.relay_host_id = ''`)
			if !hasDeltas {
				qb.WriteString(` AND r.rounds > 0 AND r.unavail_rounds < r.rounds`)
			}
			args := make([]any, 0, 2+len(targetIDs))
			args = append(args, alignRollupFromMs(fromMs, "net_rollup_5m"), toMs)
			if len(targetIDs) == 1 {
				qb.WriteString(` AND d.target_id = ?`)
				args = append(args, targetIDs[0])
			} else if len(targetIDs) > 1 {
				qb.WriteString(` AND d.target_id IN (`)
				for i, tid := range targetIDs {
					if i > 0 {
						qb.WriteByte(',')
					}
					qb.WriteByte('?')
					args = append(args, tid)
				}
				qb.WriteByte(')')
			}
			if shortWin {
				qb.WriteString(` ORDER BY r.bucket_ms ASC`)
			}

			rows, err := entry.db.Query(qb.String(), args...)
			if err != nil {
				m.releaseDB(entry)
				return nil, err
			}
			for rows.Next() {
				var (
					bucketMs                               int64
					tidStr, proto, fam, rm, relay          string
					rounds, unavail, sent, succ, mwC, p95C int
					minMs, mwSum, maxMs, p95Sum, stdWSum   float64
					rawStatus                              any
					histBlob                               []byte
				)
				if err := rows.Scan(
					&bucketMs, &tidStr, &proto, &fam, &rm, &relay,
					&rounds, &unavail, &sent, &succ,
					&minMs, &mwSum, &mwC, &maxMs, &p95Sum, &p95C, &stdWSum, &rawStatus, &histBlob,
				); err != nil {
					_ = rows.Close()
					m.releaseDB(entry)
					return out, err
				}
				var b NetRollup5mBucket
				if hasDeltas {
					k := rollupBucketKey{
						netTargetKey: netTargetKey{targetID: tidStr, protocol: proto, family: fam, routeMode: rm, relayHostID: relay},
						bucketMs:     bucketMs,
					}
					if md, hit := deltas[k]; hit {
						merged := makeDeltaFromDiskRollup(
							bucketMs, tidStr, "", "", proto, fam, rm, relay, "",
							rounds, unavail, sent, succ, 0,
							minMs, mwSum, mwC, maxMs, p95Sum, p95C, stdWSum, rawStatus, histBlob,
						)
						mergeNetRollupDeltaInto(&merged, md)
						delete(deltas, k)
						var ok bool
						b, ok = buildRollup5mBucketFromDelta(&merged)
						if !ok {
							continue
						}
					} else {
						if rounds <= 0 || unavail >= rounds {
							continue
						}
						diskD := makeDeltaFromDiskRollup(
							bucketMs, tidStr, "", "", proto, fam, rm, relay, "",
							rounds, unavail, sent, succ, 0,
							minMs, mwSum, mwC, maxMs, p95Sum, p95C, stdWSum, rawStatus, histBlob,
						)
						b, _ = buildRollup5mBucketFromDelta(&diskD)
					}
				} else {
					b = NetRollup5mBucket{
						BucketMs:     bucketMs,
						TargetID:     tidStr,
						Protocol:     model.ProbeProtocol(proto),
						Family:       fam,
						RouteMode:    model.ProbeRouteMode(rm),
						RelayHostID:  relay,
						Rounds:       rounds - unavail,
						SentCount:    sent,
						SuccessCount: succ,
						StatusCode:   decodeNetStatus(rawStatus),
						MinMs:        minMs,
						MaxMs:        maxMs,
					}
					if sent > 0 {
						lost := sent - succ
						if lost < 0 {
							lost = 0
						}
						b.LossPct = float64(lost) * 100.0 / float64(sent)
					}
					if mwC > 0 {
						b.MeanMs = mwSum / float64(mwC)
						if stdWSum > 0 {
							b.StdDevMs = stdWSum / float64(mwC)
						}
					}
					var hist []uint32
					if len(histBlob) > 0 {
						hist = model.DecodeHistBuckets(histBlob)
					}
					if len(hist) > 0 && succ > 0 {
						b.P50Ms = model.QuantileFromHistClamped(hist, 0.50, minMs, maxMs)
						b.P95Ms = model.QuantileFromHistClamped(hist, 0.95, minMs, maxMs)
					} else {
						b.P50Ms = b.MeanMs
						if p95C > 0 {
							b.P95Ms = p95Sum / float64(p95C)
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
				}
				if !shortWin && len(out) > runStart && bucketMs < prevTs {
					runs = append(runs, sliceRun{pos: runStart, end: len(out)})
					runStart = len(out)
				}
				out = append(out, b)
				prevTs = bucketMs
			}
			rerr := rows.Err()
			_ = rows.Close()
			m.releaseDB(entry)
			if rerr != nil {
				return out, rerr
			}
		}
		if attempt < 3 && hasMem && m.netCommitGen(sourceHostID) != gen0 {
			continue
		}
		if len(deltas) > 0 {
			for _, md := range deltas {
				if b, ok := buildRollup5mBucketFromDelta(md); ok {
					out = append(out, b)
				}
			}
			sort.SliceStable(out, func(i, j int) bool { return out[i].BucketMs < out[j].BucketMs })
			return out, nil
		}
		if len(runs) > 0 && len(out) > runStart {
			runs = append(runs, sliceRun{pos: runStart, end: len(out)})
			return mergeRollup5mRuns(out, runs), nil
		}
		return out, nil
	}
	return nil, nil
}

func (m *MetricsStore) queryNetRawDayDeferred(rel, sourceHostID, targetID, protocol, family, routeMode string, fromMs, toMs int64) ([]deferredNetSample, error) {
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return nil, err
	}
	defer m.releaseDB(entry)

	schema := detectNetRawSchema(entry)
	if schema == netSchemaV2 {
		return queryNetRawDayV2Deferred(entry.db, sourceHostID, targetID, protocol, family, routeMode, fromMs, toMs)
	}
	return queryNetRawDayV1Deferred(entry.db, sourceHostID, targetID, protocol, family, routeMode, fromMs, toMs)
}

func queryNetRawDayV2Deferred(db *sql.DB, sourceHostID, targetID, protocol, family, routeMode string, fromMs, toMs int64) ([]deferredNetSample, error) {
	dictMap, err := loadNetDictFiltered(db, targetID, protocol, family, routeMode)
	if err != nil {
		return nil, err
	}
	if len(dictMap) == 0 {
		return nil, nil
	}
	var qb strings.Builder
	qb.WriteString(`SELECT r.tid, r.ts_ms,
		r.sent_count, r.success_count, r.timeout_count, r.reconnects, r.loss_pct, r.avail_pct, r.status_code,
		r.min_ms, r.mean_ms, r.max_ms, r.p95_ms, r.stddev_ms, r.m2,
		COALESCE(r.dns_ms, -1), COALESCE(r.tcp_ms, -1), COALESCE(r.tls_ms, -1), COALESCE(r.relay_q_ms, -1), r.carrier_warm, r.raw_blob, r.hist_blob
		FROM net_target_dict d CROSS JOIN net_raw_v2 r ON r.tid = d.tid
		WHERE r.ts_ms >= ? AND r.ts_ms <= ?`)
	args := make([]any, 0, 6)
	args = append(args, fromMs, toMs)
	args = appendDictFilterSQL(&qb, args, targetID, protocol, family, routeMode)
	rows, err := db.Query(qb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]deferredNetSample, 0, 128)
	var runs []sliceRun
	runStart := 0
	var prevTs, lastTID int64
	var lastInfo netDictInfo
	var hasLast bool
	for rows.Next() {
		var tid int64
		var s model.NetProbeSample
		var rawStatus any
		var cw int
		var histBlob []byte
		if rows.Scan(
			&tid, &s.TimestampMs,
			&s.SentCount, &s.SuccessCount, &s.TimeoutCount, &s.Reconnects, &s.LossPct, &s.AvailPct, &rawStatus,
			&s.MinMs, &s.MeanMs, &s.MaxMs, &s.P95Ms, &s.StdDevMs, &s.M2,
			&s.DNSMs, &s.TCPConnectMs, &s.TLSHandMs, &s.RelayQueueMs, &cw, &s.RawSamplesBlob, &histBlob,
		) == nil {
			info, ok := lookupNetDict(db, dictMap, &lastTID, &lastInfo, &hasLast, tid)
			if !ok {
				continue
			}
			s.SourceID = sourceHostID
			s.TargetID = info.targetID
			s.TargetHost = info.targetHostID
			s.TargetName = info.targetName
			s.Protocol = info.protocol
			s.Family = info.family
			s.RouteMode = info.routeMode
			s.RelayHostID = info.relayHostID
			s.ResolvedIP = info.resolvedIP
			s.StatusCode = decodeNetStatus(rawStatus)
			s.CarrierWarm = cw == 1
			if len(out) > runStart && s.TimestampMs < prevTs {
				runs = append(runs, sliceRun{pos: runStart, end: len(out)})
				runStart = len(out)
			}
			out = append(out, deferredNetSample{
				tid:      tid,
				sample:   s,
				histBlob: histBlob,
			})
			prevTs = s.TimestampMs
		}
	}
	if len(runs) > 0 && len(out) > runStart {
		runs = append(runs, sliceRun{pos: runStart, end: len(out)})
		return mergeDeferredRuns(out, runs), nil
	}
	return out, nil
}

func queryNetRawDayV1Deferred(db *sql.DB, sourceHostID, targetID, protocol, family, routeMode string, fromMs, toMs int64) ([]deferredNetSample, error) {
	q := `SELECT ts_ms, target_id, target_host_id, target_name, protocol, family, route_mode, relay_host_id, resolved_ip,
		sent_count, success_count, timeout_count, reconnects, loss_pct, avail_pct, status_code,
		min_ms, mean_ms, max_ms, p95_ms, stddev_ms, m2,
		COALESCE(dns_ms, -1), COALESCE(tcp_ms, -1), COALESCE(tls_ms, -1), COALESCE(relay_q_ms, -1), carrier_warm, raw_blob, hist_json
		FROM net_raw WHERE ts_ms >= ? AND ts_ms <= ?`
	args := []any{fromMs, toMs}
	if targetID != "" {
		q += ` AND target_id = ?`
		args = append(args, targetID)
	}
	if protocol != "" {
		q += ` AND protocol = ?`
		args = append(args, protocol)
	}
	if family != "" {
		q += ` AND family = ?`
		args = append(args, family)
	}
	if routeMode != "" {
		q += ` AND route_mode = ?`
		args = append(args, routeMode)
	}
	q += ` ORDER BY ts_ms`
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []deferredNetSample
	for rows.Next() {
		var s model.NetProbeSample
		var proto, rm, hj string
		var cw int
		if rows.Scan(
			&s.TimestampMs, &s.TargetID, &s.TargetHost, &s.TargetName, &proto, &s.Family, &rm, &s.RelayHostID, &s.ResolvedIP,
			&s.SentCount, &s.SuccessCount, &s.TimeoutCount, &s.Reconnects, &s.LossPct, &s.AvailPct, &s.StatusCode,
			&s.MinMs, &s.MeanMs, &s.MaxMs, &s.P95Ms, &s.StdDevMs, &s.M2,
			&s.DNSMs, &s.TCPConnectMs, &s.TLSHandMs, &s.RelayQueueMs, &cw, &s.RawSamplesBlob, &hj,
		) == nil {
			s.SourceID = sourceHostID
			s.Protocol = model.ProbeProtocol(proto)
			s.RouteMode = model.ProbeRouteMode(rm)
			s.CarrierWarm = cw == 1
			out = append(out, deferredNetSample{
				sample:   s,
				histJSON: hj,
			})
		}
	}
	return out, nil
}

// NetProbeAggRow 为流式网络聚合专用的轻量行投影（跳过 DNS/TCP/TLS/IP 等无关列，且不做逐行 P50 排序）。
type NetProbeAggRow struct {
	TimestampMs  int64
	TargetID     string
	TargetHost   string
	TargetName   string
	Protocol     model.ProbeProtocol
	Family       string
	RouteMode    model.ProbeRouteMode
	RelayHostID  string
	SentCount    int
	SuccessCount int
	StatusCode   string
	MinMs        float64
	MeanMs       float64
	MaxMs        float64
	P95Ms        float64
	StdDevMs     float64
	RawBlob      []byte
	HistJSON     string
	HistBuckets  []uint32
	Rounds       int // 原始样本为 1（0 等价 1）；来自 Rollup 桶时为该桶合并的轮次数，确保覆盖率准确
}

// StreamNetProbeRaw 为 GetNetworkOverview 提供的独立流式聚合读路径：
// 1. 仅投影统计必需列并在 SQL 层下推 diag/relay/target_id 过滤；
// 2. 支持 targetIDs 批量 IN 查询，消除反向镜像逐目标 N+1 开关 SQLite；
// 3. 自动兼容 V1/V2 日分片，长跨度（>48h）或超期分片自动无缝从 rollup.db 流式读取（速度提升 20~100x）。
func (m *MetricsStore) StreamNetProbeRaw(
	sourceHostID string,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
	fn func(row NetProbeAggRow),
) error {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return err
	}
	spanMs := toMs - fromMs
	if excludeDiagAndRelay && spanMs > 48*3600*1000 && m.isNetRollupReady(sourceHostID) {
		table := "net_rollup_5m"
		if spanMs > 30*24*3600*1000 {
			table = "net_rollup_1h"
		}
		cnt, err := m.streamNetRollupMerged(sourceHostID, table, targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs, fn)
		if err != nil {
			return err
		}
		if cnt == 0 && table == "net_rollup_5m" {
			_, err = m.streamNetRollupMerged(sourceHostID, "net_rollup_1h", targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs, fn)
			return err
		}
		return nil
	}

	memRaw, memByKey, memDays, minMemTs, maxMemTs := m.snapshotNetRawFiltered(sourceHostID, "", targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs)
	emit := fn
	if len(memByKey) > 0 {
		emit = func(row NetProbeAggRow) {
			if row.TimestampMs >= minMemTs && row.TimestampMs <= maxMemTs {
				k := netRawSampleKey{
					targetID:    row.TargetID,
					protocol:    string(row.Protocol),
					family:      row.Family,
					routeMode:   string(row.RouteMode),
					relayHostID: row.RelayHostID,
					tsMs:        row.TimestampMs,
				}
				if _, dup := memByKey[k]; dup {
					return
				}
			}
			fn(row)
		}
	}

	rollupExists := m.hasShard(filepath.Join("network", sourceHostID, "rollup.db"))
	days := enumerateUTCDays(fromMs, toMs)
	for _, day := range days {
		rel := filepath.Join("network", sourceHostID, "raw_"+day+".db")
		if !m.hasShard(rel) {
			if _, hasMemDay := memDays[day]; !hasMemDay && rollupExists {
				lo, hi := dayBoundsMs(day, fromMs, toMs)
				if lo <= hi {
					if err := m.ensureNetRollupRecovered(sourceHostID); err != nil {
						return err
					}
					cnt, err := m.streamNetRollup(sourceHostID, "net_rollup_5m", targetIDs, protocol, family, routeMode, excludeDiagAndRelay, lo, hi, fn)
					if err != nil {
						return err
					}
					if cnt == 0 {
						if _, err := m.streamNetRollup(sourceHostID, "net_rollup_1h", targetIDs, protocol, family, routeMode, excludeDiagAndRelay, lo, hi, fn); err != nil {
							return err
						}
					}
				}
			}
			continue
		}
		if err := m.streamNetRawDay(rel, targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs, emit); err != nil {
			return err
		}
	}
	for _, s := range memRaw {
		fn(buildAggRowFromMemSample(s))
	}
	return nil
}

// StreamNetRollup5m 直接流式读取指定源主机的 net_rollup_5m 桶并合并内存未落盘增量（B9/B11：不触发强制刷盘）。
func (m *MetricsStore) StreamNetRollup5m(
	sourceHostID string,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
	fn func(row NetProbeAggRow),
) (int, error) {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return 0, err
	}
	if toMs < fromMs {
		return 0, nil
	}
	return m.streamNetRollupMerged(sourceHostID, "net_rollup_5m", targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs, fn)
}

func (m *MetricsStore) streamNetRollupMerged(
	sourceHostID, table string,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
	fn func(row NetProbeAggRow),
) (int, error) {
	if err := m.ensureNetRollupRecovered(sourceHostID); err != nil {
		return 0, err
	}
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	for attempt := 0; attempt < 4; attempt++ {
		gen0, hasMem, deltas := m.snapshotNetRollupDeltas(sourceHostID, table, "", targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs)
		if !hasMem {
			if !m.hasShard(rel) {
				return 0, nil
			}
			return m.streamNetRollup(sourceHostID, table, targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs, fn)
		}
		var buffered []NetProbeAggRow
		if m.hasShard(rel) {
			entry, err := m.acquireDB(rel, "", false)
			if err != nil {
				return 0, err
			}
			var qb strings.Builder
			qb.WriteString(`SELECT r.bucket_ms, d.target_id, d.target_host_id, d.target_name, d.protocol, d.family, d.route_mode, d.relay_host_id,
				r.rounds, r.unavail_rounds, r.sent_count, r.success_count, r.min_ms, r.mean_w_sum, r.mean_w_cnt, r.max_ms, r.p95_sum, r.p95_cnt, r.stddev_w_sum, r.last_status, r.hist_blob
				FROM `)
			if useRollupTimeIndex(table, fromMs, toMs, len(targetIDs) > 0) {
				qb.WriteString(table + ` r JOIN net_target_dict d ON d.tid = r.tid`)
			} else {
				qb.WriteString(`net_target_dict d CROSS JOIN ` + table + ` r ON r.tid = d.tid`)
			}
			qb.WriteString(` WHERE r.bucket_ms >= ? AND r.bucket_ms <= ?`)
			args := []any{alignRollupFromMs(fromMs, table), toMs}
			if len(targetIDs) == 1 {
				qb.WriteString(` AND d.target_id = ?`)
				args = append(args, targetIDs[0])
			} else if len(targetIDs) > 1 {
				qb.WriteString(` AND d.target_id IN (`)
				for i, tid := range targetIDs {
					if i > 0 {
						qb.WriteByte(',')
					}
					qb.WriteByte('?')
					args = append(args, tid)
				}
				qb.WriteByte(')')
			}
			if excludeDiagAndRelay {
				qb.WriteString(` AND d.target_id NOT LIKE 'diag_%' AND d.route_mode != 'relay' AND d.relay_host_id = ''`)
			}
			if protocol != "" {
				qb.WriteString(` AND d.protocol = ?`)
				args = append(args, protocol)
			}
			if family != "" {
				qb.WriteString(` AND d.family = ?`)
				args = append(args, family)
			}
			if routeMode != "" {
				qb.WriteString(` AND d.route_mode = ?`)
				args = append(args, routeMode)
			}
			rows, err := entry.db.Query(qb.String(), args...)
			if err != nil {
				m.releaseDB(entry)
				return 0, err
			}
			for rows.Next() {
				var bucketMs int64
				var tidStr, th, tn, proto, fam, rm, relay string
				var rounds, unavail, sent, succ, meanWCnt, p95Cnt int
				var minMs, meanWSum, maxMs, p95Sum, stdWSum float64
				var rawStatus any
				var histBlob []byte
				if err := rows.Scan(
					&bucketMs, &tidStr, &th, &tn, &proto, &fam, &rm, &relay,
					&rounds, &unavail, &sent, &succ, &minMs, &meanWSum, &meanWCnt, &maxMs, &p95Sum, &p95Cnt, &stdWSum, &rawStatus, &histBlob,
				); err != nil {
					_ = rows.Close()
					m.releaseDB(entry)
					return 0, err
				}
				diskD := makeDeltaFromDiskRollup(
					bucketMs, tidStr, th, tn, proto, fam, rm, relay, "",
					rounds, unavail, sent, succ, 0,
					minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum, rawStatus, histBlob,
				)
				k := rollupBucketKey{netTargetKey: diskD.meta.netTargetKey, bucketMs: bucketMs}
				if md, hit := deltas[k]; hit {
					mergeNetRollupDeltaInto(&diskD, md)
					delete(deltas, k)
				}
				buffered = append(buffered, buildAggRowFromRollupDelta(sourceHostID, &diskD))
			}
			rerr := rows.Err()
			_ = rows.Close()
			m.releaseDB(entry)
			if rerr != nil {
				return 0, rerr
			}
		}
		if attempt < 3 && m.netCommitGen(sourceHostID) != gen0 {
			continue
		}
		for _, md := range deltas {
			buffered = append(buffered, buildAggRowFromRollupDelta(sourceHostID, md))
		}
		for _, row := range buffered {
			fn(row)
		}
		return len(buffered), nil
	}
	return 0, nil
}

func (m *MetricsStore) streamNetRollup(
	sourceHostID, table string,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
	fn func(row NetProbeAggRow),
) (int, error) {
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return 0, err
	}
	defer m.releaseDB(entry)

	var qb strings.Builder
	qb.WriteString(`SELECT r.bucket_ms, d.target_id, d.target_host_id, d.target_name, d.protocol, d.family, d.route_mode, d.relay_host_id,
		r.rounds, r.unavail_rounds, r.sent_count, r.success_count, r.min_ms, r.mean_w_sum, r.mean_w_cnt, r.max_ms, r.p95_sum, r.p95_cnt, r.stddev_w_sum, r.last_status, r.hist_blob
		FROM `)
	if useRollupTimeIndex(table, fromMs, toMs, len(targetIDs) > 0) {
		qb.WriteString(table + ` r JOIN net_target_dict d ON d.tid = r.tid`)
	} else {
		qb.WriteString(`net_target_dict d CROSS JOIN ` + table + ` r ON r.tid = d.tid`)
	}
	qb.WriteString(` WHERE r.bucket_ms >= ? AND r.bucket_ms <= ?`)
	args := []any{alignRollupFromMs(fromMs, table), toMs}
	if len(targetIDs) == 1 {
		qb.WriteString(` AND d.target_id = ?`)
		args = append(args, targetIDs[0])
	} else if len(targetIDs) > 1 {
		qb.WriteString(` AND d.target_id IN (`)
		for i, tid := range targetIDs {
			if i > 0 {
				qb.WriteByte(',')
			}
			qb.WriteByte('?')
			args = append(args, tid)
		}
		qb.WriteByte(')')
	}
	if excludeDiagAndRelay {
		qb.WriteString(` AND d.target_id NOT LIKE 'diag_%' AND d.route_mode != 'relay' AND d.relay_host_id = ''`)
	}
	if protocol != "" {
		qb.WriteString(` AND d.protocol = ?`)
		args = append(args, protocol)
	}
	if family != "" {
		qb.WriteString(` AND d.family = ?`)
		args = append(args, family)
	}
	if routeMode != "" {
		qb.WriteString(` AND d.route_mode = ?`)
		args = append(args, routeMode)
	}
	rows, err := entry.db.Query(qb.String(), args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var bucketMs int64
		var tidStr, th, tn, proto, fam, rm, relay string
		var rounds, unavail, sent, succ, meanWCnt, p95Cnt int
		var minMs, meanWSum, maxMs, p95Sum, stdWSum float64
		var rawStatus any
		var histBlob []byte
		if err := rows.Scan(
			&bucketMs, &tidStr, &th, &tn, &proto, &fam, &rm, &relay,
			&rounds, &unavail, &sent, &succ, &minMs, &meanWSum, &meanWCnt, &maxMs, &p95Sum, &p95Cnt, &stdWSum, &rawStatus, &histBlob,
		); err != nil {
			return count, err
		}
		s := buildNetSampleFromRollupOpts(
			sourceHostID, bucketMs, tidStr, th, tn, proto, fam, rm, relay, "",
			rounds, unavail, sent, succ, 0,
			minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum, rawStatus, histBlob, false,
		)
		fn(NetProbeAggRow{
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
			Rounds:       rounds,
		})
		count++
	}
	return count, rows.Err()
}

func (m *MetricsStore) streamNetRawDay(
	rel string,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
	fn func(row NetProbeAggRow),
) error {
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return err
	}
	defer m.releaseDB(entry)

	schema := detectNetRawSchema(entry)
	if schema == netSchemaV2 {
		return streamNetRawDayV2(entry.db, targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs, fn)
	}
	return streamNetRawDayV1(entry.db, targetIDs, protocol, family, routeMode, excludeDiagAndRelay, fromMs, toMs, fn)
}

func streamNetRawDayV2(
	db *sql.DB,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
	fn func(row NetProbeAggRow),
) error {
	var qb strings.Builder
	qb.WriteString(`SELECT r.ts_ms, d.target_id, d.target_host_id, d.target_name, d.protocol, d.family, d.route_mode, d.relay_host_id,
		r.sent_count, r.success_count, r.status_code, r.min_ms, r.mean_ms, r.max_ms, r.p95_ms, r.stddev_ms, r.raw_blob, r.hist_blob
		FROM net_target_dict d CROSS JOIN net_raw_v2 r ON r.tid = d.tid
		WHERE r.ts_ms >= ? AND r.ts_ms <= ?`)
	args := []any{fromMs, toMs}
	if len(targetIDs) == 1 {
		qb.WriteString(` AND d.target_id = ?`)
		args = append(args, targetIDs[0])
	} else if len(targetIDs) > 1 {
		qb.WriteString(` AND d.target_id IN (`)
		for i, tid := range targetIDs {
			if i > 0 {
				qb.WriteByte(',')
			}
			qb.WriteByte('?')
			args = append(args, tid)
		}
		qb.WriteByte(')')
	}
	if excludeDiagAndRelay {
		qb.WriteString(` AND d.target_id NOT LIKE 'diag_%' AND d.route_mode != 'relay' AND d.relay_host_id = ''`)
	}
	if protocol != "" {
		qb.WriteString(` AND d.protocol = ?`)
		args = append(args, protocol)
	}
	if family != "" {
		qb.WriteString(` AND d.family = ?`)
		args = append(args, family)
	}
	if routeMode != "" {
		qb.WriteString(` AND d.route_mode = ?`)
		args = append(args, routeMode)
	}
	rows, err := db.Query(qb.String(), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var r NetProbeAggRow
		var proto, rm string
		var rawStatus any
		var histBlob []byte
		if err := rows.Scan(
			&r.TimestampMs, &r.TargetID, &r.TargetHost, &r.TargetName, &proto, &r.Family, &rm, &r.RelayHostID,
			&r.SentCount, &r.SuccessCount, &rawStatus, &r.MinMs, &r.MeanMs, &r.MaxMs, &r.P95Ms, &r.StdDevMs, &r.RawBlob, &histBlob,
		); err != nil {
			return err
		}
		r.Protocol = model.ProbeProtocol(proto)
		r.RouteMode = model.ProbeRouteMode(rm)
		r.StatusCode = decodeNetStatus(rawStatus)
		if len(histBlob) > 0 {
			r.HistBuckets = model.DecodeHistBuckets(histBlob)
		}
		r.Rounds = 1
		fn(r)
	}
	return rows.Err()
}

func streamNetRawDayV1(
	db *sql.DB,
	targetIDs []string,
	protocol, family, routeMode string,
	excludeDiagAndRelay bool,
	fromMs, toMs int64,
	fn func(row NetProbeAggRow),
) error {
	var qb strings.Builder
	qb.WriteString(`SELECT ts_ms, target_id, target_host_id, target_name, protocol, family, route_mode, relay_host_id,
		sent_count, success_count, status_code, min_ms, mean_ms, max_ms, p95_ms, stddev_ms, raw_blob, hist_json
		FROM net_raw WHERE ts_ms >= ? AND ts_ms <= ?`)
	args := []any{fromMs, toMs}
	if len(targetIDs) == 1 {
		qb.WriteString(` AND target_id = ?`)
		args = append(args, targetIDs[0])
	} else if len(targetIDs) > 1 {
		qb.WriteString(` AND target_id IN (`)
		for i, tid := range targetIDs {
			if i > 0 {
				qb.WriteByte(',')
			}
			qb.WriteByte('?')
			args = append(args, tid)
		}
		qb.WriteByte(')')
	}
	if excludeDiagAndRelay {
		qb.WriteString(` AND target_id NOT LIKE 'diag_%' AND route_mode != 'relay' AND relay_host_id = ''`)
	}
	if protocol != "" {
		qb.WriteString(` AND protocol = ?`)
		args = append(args, protocol)
	}
	if family != "" {
		qb.WriteString(` AND family = ?`)
		args = append(args, family)
	}
	if routeMode != "" {
		qb.WriteString(` AND route_mode = ?`)
		args = append(args, routeMode)
	}
	rows, err := db.Query(qb.String(), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var r NetProbeAggRow
		var proto, rm string
		if err := rows.Scan(
			&r.TimestampMs, &r.TargetID, &r.TargetHost, &r.TargetName, &proto, &r.Family, &rm, &r.RelayHostID,
			&r.SentCount, &r.SuccessCount, &r.StatusCode, &r.MinMs, &r.MeanMs, &r.MaxMs, &r.P95Ms, &r.StdDevMs, &r.RawBlob, &r.HistJSON,
		); err != nil {
			return err
		}
		r.Protocol = model.ProbeProtocol(proto)
		r.RouteMode = model.ProbeRouteMode(rm)
		r.Rounds = 1
		fn(r)
	}
	return rows.Err()
}

// NetProbeLinkRow 链路决策专用的纯标量投影（绝不读取 raw_blob 与 hist_json/hist_blob，显著降低 IO 与内存分配）。
type NetProbeLinkRow struct {
	TimestampMs  int64
	TargetID     string
	Protocol     model.ProbeProtocol
	Family       string
	SentCount    int
	SuccessCount int
	StatusCode   string
	MeanMs       float64
	P95Ms        float64
}

// QueryNetProbeLinkRows 按源主机与指定目标列表执行支持 context 的纯标量直连质量查询，
// 单次扫描可由调用方同时分桶短/长窗口，显式返回取消或存储错误。
func (m *MetricsStore) QueryNetProbeLinkRows(
	ctx context.Context,
	sourceHostID string,
	targetIDs []string,
	fromMs, toMs int64,
	fn func(row NetProbeLinkRow),
) error {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return err
	}
	if len(targetIDs) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	memRaw, memByKey, _, minMemTs, maxMemTs := m.snapshotNetRawFiltered(sourceHostID, "", targetIDs, "", "", "", true, fromMs, toMs)
	emit := fn
	if len(memByKey) > 0 {
		// QueryNetProbeLinkRows 仅查询直连（relay_host_id=''），按 (targetID, protocol, family, tsMs) 匹配内存覆盖项
		type linkKey struct {
			targetID string
			protocol string
			family   string
			tsMs     int64
		}
		seenLink := make(map[linkKey]struct{}, len(memRaw))
		for _, s := range memRaw {
			seenLink[linkKey{targetID: s.TargetID, protocol: string(s.Protocol), family: s.Family, tsMs: s.TimestampMs}] = struct{}{}
		}
		emit = func(row NetProbeLinkRow) {
			if row.TimestampMs >= minMemTs && row.TimestampMs <= maxMemTs {
				if _, dup := seenLink[linkKey{targetID: row.TargetID, protocol: string(row.Protocol), family: row.Family, tsMs: row.TimestampMs}]; dup {
					return
				}
			}
			fn(row)
		}
	}
	days := enumerateUTCDays(fromMs, toMs)
	for _, day := range days {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := filepath.Join("network", sourceHostID, "raw_"+day+".db")
		if !m.hasShard(rel) {
			continue
		}
		if err := m.queryNetLinkRowsDay(ctx, rel, targetIDs, fromMs, toMs, emit); err != nil {
			return err
		}
	}
	for _, s := range memRaw {
		fn(NetProbeLinkRow{
			TimestampMs:  s.TimestampMs,
			TargetID:     s.TargetID,
			Protocol:     s.Protocol,
			Family:       s.Family,
			SentCount:    s.SentCount,
			SuccessCount: s.SuccessCount,
			StatusCode:   s.StatusCode,
			MeanMs:       s.MeanMs,
			P95Ms:        s.P95Ms,
		})
	}
	return nil
}

func (m *MetricsStore) queryNetLinkRowsDay(
	ctx context.Context,
	rel string,
	targetIDs []string,
	fromMs, toMs int64,
	fn func(row NetProbeLinkRow),
) error {
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return err
	}
	defer m.releaseDB(entry)

	schema := detectNetRawSchema(entry)
	var qb strings.Builder
	args := make([]any, 0, 2+len(targetIDs))
	args = append(args, fromMs, toMs)
	if schema == netSchemaV2 {
		qb.WriteString(`SELECT r.ts_ms, d.target_id, d.protocol, d.family, r.sent_count, r.success_count, r.status_code, r.mean_ms, r.p95_ms
			FROM net_target_dict d CROSS JOIN net_raw_v2 r ON r.tid = d.tid
			WHERE r.ts_ms >= ? AND r.ts_ms <= ? AND d.target_id NOT LIKE 'diag_%' AND d.route_mode != 'relay' AND d.relay_host_id = ''`)
		if len(targetIDs) == 1 {
			qb.WriteString(` AND d.target_id = ?`)
			args = append(args, targetIDs[0])
		} else {
			qb.WriteString(` AND d.target_id IN (`)
			for i, tid := range targetIDs {
				if i > 0 {
					qb.WriteByte(',')
				}
				qb.WriteByte('?')
				args = append(args, tid)
			}
			qb.WriteByte(')')
		}
	} else {
		qb.WriteString(`SELECT ts_ms, target_id, protocol, family, sent_count, success_count, status_code, mean_ms, p95_ms
			FROM net_raw WHERE ts_ms >= ? AND ts_ms <= ? AND target_id NOT LIKE 'diag_%' AND route_mode != 'relay' AND relay_host_id = ''`)
		if len(targetIDs) == 1 {
			qb.WriteString(` AND target_id = ?`)
			args = append(args, targetIDs[0])
		} else {
			qb.WriteString(` AND target_id IN (`)
			for i, tid := range targetIDs {
				if i > 0 {
					qb.WriteByte(',')
				}
				qb.WriteByte('?')
				args = append(args, tid)
			}
			qb.WriteByte(')')
		}
	}
	rows, err := entry.db.QueryContext(ctx, qb.String(), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var r NetProbeLinkRow
		var proto string
		var rawStatus any
		if err := rows.Scan(
			&r.TimestampMs, &r.TargetID, &proto, &r.Family,
			&r.SentCount, &r.SuccessCount, &rawStatus, &r.MeanMs, &r.P95Ms,
		); err != nil {
			return err
		}
		r.Protocol = model.ProbeProtocol(proto)
		r.StatusCode = decodeNetStatus(rawStatus)
		fn(r)
	}
	return rows.Err()
}

// NetProbeWindowStats 表示某条网络探测链路在指定历史时间窗内的稳健统计聚合结果（供动态基线与规则试算使用）。
type NetProbeWindowStats struct {
	TargetID     string
	TargetName   string
	Protocol     string
	Family       string
	RouteMode    string
	Count        int     // 总有效探测轮次（不含 icmp_unavailable）
	LatCount     int     // 含有效延迟样本的轮次
	MedianMs     float64 // 稳健中位数 P50（抗单点尖峰）
	MeanMs       float64 // 算术平均延迟
	P95Ms        float64 // 窗口 P95 延迟
	AvgLossPct   float64 // 窗口聚合丢包率
	SentTotal    int64
	SuccessTotal int64
	LatestTsMs   int64
	LatestMeanMs float64
	LatestP95Ms  float64
	LatestStdMs  float64
	LatestLoss   float64
}

type netWindowAcc struct {
	targetID     string
	targetName   string
	protocol     string
	family       string
	routeMode    string
	count        int
	latVals      []float64
	p95Vals      []float64
	meanSum      float64
	sentTotal    int64
	successTotal int64
	latestTsMs   int64
	latestMeanMs float64
	latestP95Ms  float64
	latestStdMs  float64
	latestLoss   float64
}

func (a *netWindowAcc) finalize() NetProbeWindowStats {
	st := NetProbeWindowStats{
		TargetID:     a.targetID,
		TargetName:   a.targetName,
		Protocol:     a.protocol,
		Family:       a.family,
		RouteMode:    a.routeMode,
		Count:        a.count,
		LatCount:     len(a.latVals),
		SentTotal:    a.sentTotal,
		SuccessTotal: a.successTotal,
		LatestTsMs:   a.latestTsMs,
		LatestMeanMs: a.latestMeanMs,
		LatestP95Ms:  a.latestP95Ms,
		LatestStdMs:  a.latestStdMs,
		LatestLoss:   a.latestLoss,
	}
	if len(a.latVals) > 0 {
		st.MeanMs = a.meanSum / float64(len(a.latVals))
		st.MedianMs = percentileFloat64(a.latVals, 0.50)
	}
	if len(a.p95Vals) > 0 {
		st.P95Ms = percentileFloat64(a.p95Vals, 0.95)
	} else if len(a.latVals) > 0 {
		st.P95Ms = percentileFloat64(a.latVals, 0.95)
	}
	if a.sentTotal > 0 {
		lost := a.sentTotal - a.successTotal
		if lost < 0 {
			lost = 0
		}
		st.AvgLossPct = float64(lost) * 100.0 / float64(a.sentTotal)
	}
	return st
}

type netWindowEmitFn func(key string, ts int64, tid, tname, proto, fam, rmode string, sent, succ int, loss, meanMs, p95Ms, stdMs float64)

// QueryNetProbeWindowStats 统计单条探测链路在 [fromMs, toMs] 窗口内的稳健历史基线（跳过 diag_* 与 icmp_unavailable）。
func (m *MetricsStore) QueryNetProbeWindowStats(
	ctx context.Context,
	sourceHostID, targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
) (NetProbeWindowStats, error) {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return NetProbeWindowStats{}, err
	}
	if toMs <= fromMs || targetID == "" {
		return NetProbeWindowStats{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	acc := &netWindowAcc{
		targetID:  targetID,
		protocol:  protocol,
		family:    family,
		routeMode: routeMode,
	}
	emit := func(key string, ts int64, tid, tname, proto, fam, rmode string, sent, succ int, loss, meanMs, p95Ms, stdMs float64) {
		_ = key
		if acc.targetName == "" && tname != "" {
			acc.targetName = tname
		}
		acc.count++
		acc.sentTotal += int64(sent)
		acc.successTotal += int64(succ)
		if succ > 0 && meanMs > 0 {
			acc.latVals = append(acc.latVals, meanMs)
			acc.meanSum += meanMs
			if p95Ms > 0 {
				acc.p95Vals = append(acc.p95Vals, p95Ms)
			} else {
				acc.p95Vals = append(acc.p95Vals, meanMs)
			}
		}
		if ts >= acc.latestTsMs {
			acc.latestTsMs = ts
			acc.latestMeanMs = meanMs
			acc.latestP95Ms = p95Ms
			acc.latestStdMs = stdMs
			acc.latestLoss = loss
		}
	}
	if err := m.scanNetWindowRange(ctx, sourceHostID, targetID, protocol, family, routeMode, fromMs, toMs, emit); err != nil {
		return NetProbeWindowStats{}, err
	}
	return acc.finalize(), nil
}

// QueryHostNetProbeWindowStatsBatch 一次性扫描指定源主机在 [fromMs, toMs] 内的全部链路统计，供规则试算预览高速聚合。
// 返回 map 的键格式为 "targetID:protocol:family:routeMode"。
func (m *MetricsStore) QueryHostNetProbeWindowStatsBatch(
	ctx context.Context,
	sourceHostID string,
	fromMs, toMs int64,
) (map[string]NetProbeWindowStats, error) {
	if err := model.SafeHostID(sourceHostID); err != nil {
		return nil, err
	}
	out := make(map[string]NetProbeWindowStats)
	if toMs <= fromMs {
		return out, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	accs := make(map[string]*netWindowAcc)
	emit := func(key string, ts int64, tid, tname, proto, fam, rmode string, sent, succ int, loss, meanMs, p95Ms, stdMs float64) {
		acc, ok := accs[key]
		if !ok {
			acc = &netWindowAcc{
				targetID:   tid,
				targetName: tname,
				protocol:   proto,
				family:     fam,
				routeMode:  rmode,
			}
			accs[key] = acc
		} else if acc.targetName == "" && tname != "" {
			acc.targetName = tname
		}
		acc.count++
		acc.sentTotal += int64(sent)
		acc.successTotal += int64(succ)
		if succ > 0 && meanMs > 0 {
			acc.latVals = append(acc.latVals, meanMs)
			acc.meanSum += meanMs
			if p95Ms > 0 {
				acc.p95Vals = append(acc.p95Vals, p95Ms)
			} else {
				acc.p95Vals = append(acc.p95Vals, meanMs)
			}
		}
		if ts >= acc.latestTsMs {
			acc.latestTsMs = ts
			acc.latestMeanMs = meanMs
			acc.latestP95Ms = p95Ms
			acc.latestStdMs = stdMs
			acc.latestLoss = loss
		}
	}
	if err := m.scanNetWindowRange(ctx, sourceHostID, "", "", "", "", fromMs, toMs, emit); err != nil {
		return nil, err
	}
	for k, a := range accs {
		out[k] = a.finalize()
	}
	return out, nil
}

func (m *MetricsStore) scanNetWindowRange(
	ctx context.Context,
	sourceHostID, targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
	fn netWindowEmitFn,
) error {
	spanMs := toMs - fromMs
	if spanMs > 48*3600*1000 && m.isNetRollupReady(sourceHostID) {
		table := "net_rollup_5m"
		if spanMs > 30*24*3600*1000 {
			table = "net_rollup_1h"
		}
		cnt, err := m.scanNetWindowRollupMerged(ctx, sourceHostID, table, targetID, protocol, family, routeMode, fromMs, toMs, fn)
		if err != nil {
			return err
		}
		if cnt == 0 && table == "net_rollup_5m" {
			_, err = m.scanNetWindowRollupMerged(ctx, sourceHostID, "net_rollup_1h", targetID, protocol, family, routeMode, fromMs, toMs, fn)
			return err
		}
		return nil
	}

	memRaw, memByKey, memDays, minMemTs, maxMemTs := m.snapshotNetRawFiltered(sourceHostID, targetID, nil, protocol, family, routeMode, false, fromMs, toMs)
	type winKey struct {
		key string
		ts  int64
	}
	var memWinSet map[winKey]struct{}
	if len(memByKey) > 0 {
		memWinSet = make(map[winKey]struct{}, len(memRaw))
		for _, s := range memRaw {
			if strings.HasPrefix(s.TargetID, "diag_") {
				continue
			}
			k := s.TargetID + ":" + string(s.Protocol) + ":" + s.Family + ":" + string(s.RouteMode)
			memWinSet[winKey{key: k, ts: s.TimestampMs}] = struct{}{}
		}
	}
	emit := fn
	if len(memWinSet) > 0 {
		emit = func(key string, ts int64, tid, tname, proto, fam, rmode string, sent, succ int, loss, meanMs, p95Ms, stdMs float64) {
			if ts >= minMemTs && ts <= maxMemTs {
				if _, dup := memWinSet[winKey{key: key, ts: ts}]; dup {
					return
				}
			}
			fn(key, ts, tid, tname, proto, fam, rmode, sent, succ, loss, meanMs, p95Ms, stdMs)
		}
	}

	rollupExists := m.hasShard(filepath.Join("network", sourceHostID, "rollup.db"))
	days := enumerateUTCDays(fromMs, toMs)
	for _, day := range days {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := filepath.Join("network", sourceHostID, "raw_"+day+".db")
		if !m.hasShard(rel) {
			if _, hasMemDay := memDays[day]; !hasMemDay && rollupExists {
				lo, hi := dayBoundsMs(day, fromMs, toMs)
				if lo <= hi {
					if err := m.ensureNetRollupRecovered(sourceHostID); err != nil {
						return err
					}
					cnt, err := m.scanNetWindowRollup(ctx, sourceHostID, "net_rollup_5m", targetID, protocol, family, routeMode, lo, hi, fn)
					if err != nil {
						return err
					}
					if cnt == 0 {
						if _, err := m.scanNetWindowRollup(ctx, sourceHostID, "net_rollup_1h", targetID, protocol, family, routeMode, lo, hi, fn); err != nil {
							return err
						}
					}
				}
			}
			continue
		}
		if err := m.scanNetWindowDay(ctx, rel, targetID, protocol, family, routeMode, fromMs, toMs, emit); err != nil {
			return err
		}
	}
	for _, s := range memRaw {
		if strings.HasPrefix(s.TargetID, "diag_") || s.StatusCode == "icmp_unavailable" {
			continue
		}
		key := s.TargetID + ":" + string(s.Protocol) + ":" + s.Family + ":" + string(s.RouteMode)
		fn(key, s.TimestampMs, s.TargetID, s.TargetName, string(s.Protocol), s.Family, string(s.RouteMode), s.SentCount, s.SuccessCount, s.LossPct, s.MeanMs, s.P95Ms, s.StdDevMs)
	}
	return nil
}

func (m *MetricsStore) scanNetWindowRollupMerged(
	ctx context.Context,
	sourceHostID, table, targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
	fn netWindowEmitFn,
) (int, error) {
	if err := m.ensureNetRollupRecovered(sourceHostID); err != nil {
		return 0, err
	}
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	for attempt := 0; attempt < 4; attempt++ {
		gen0, hasMem, deltas := m.snapshotNetRollupDeltas(sourceHostID, table, targetID, nil, protocol, family, routeMode, false, fromMs, toMs)
		if !hasMem {
			if !m.hasShard(rel) {
				return 0, nil
			}
			return m.scanNetWindowRollup(ctx, sourceHostID, table, targetID, protocol, family, routeMode, fromMs, toMs, fn)
		}
		type winItem struct {
			key, tid, tname, proto, fam, rmode string
			ts                                 int64
			sent, succ                         int
			loss, meanMs, p95Ms, stdMs         float64
		}
		var items []winItem
		pushDelta := func(d *netRollupDelta) {
			if d.rounds <= 0 || d.unavailRounds >= d.rounds || strings.HasPrefix(d.meta.targetID, "diag_") {
				return
			}
			row := buildAggRowFromRollupDelta(sourceHostID, d)
			var loss float64
			if row.SentCount > 0 {
				lost := row.SentCount - row.SuccessCount
				if lost < 0 {
					lost = 0
				}
				loss = math.Round(float64(lost)*10000.0/float64(row.SentCount)) / 100.0
			}
			key := d.meta.targetID + ":" + d.meta.protocol + ":" + d.meta.family + ":" + d.meta.routeMode
			items = append(items, winItem{
				key: key, ts: d.bucketMs, tid: d.meta.targetID, tname: d.meta.targetName,
				proto: d.meta.protocol, fam: d.meta.family, rmode: d.meta.routeMode,
				sent: row.SentCount, succ: row.SuccessCount, loss: loss,
				meanMs: row.MeanMs, p95Ms: row.P95Ms, stdMs: row.StdDevMs,
			})
		}
		if m.hasShard(rel) {
			entry, err := m.acquireDB(rel, "", false)
			if err != nil {
				return 0, err
			}
			var qb strings.Builder
			qb.WriteString(`SELECT r.bucket_ms, d.target_id, d.target_name, d.protocol, d.family, d.route_mode, d.relay_host_id,
				r.rounds, r.unavail_rounds, r.sent_count, r.success_count, r.min_ms, r.mean_w_sum, r.mean_w_cnt, r.max_ms, r.p95_sum, r.p95_cnt, r.stddev_w_sum, r.last_status, r.hist_blob
				FROM `)
			if useRollupTimeIndex(table, fromMs, toMs, targetID != "") {
				qb.WriteString(table + ` r JOIN net_target_dict d ON d.tid = r.tid`)
			} else {
				qb.WriteString(`net_target_dict d CROSS JOIN ` + table + ` r ON r.tid = d.tid`)
			}
			qb.WriteString(` WHERE r.bucket_ms >= ? AND r.bucket_ms <= ? AND d.target_id NOT LIKE 'diag_%'`)
			args := []any{alignRollupFromMs(fromMs, table), toMs}
			args = appendDictFilterSQL(&qb, args, targetID, protocol, family, routeMode)
			rows, err := entry.db.QueryContext(ctx, qb.String(), args...)
			if err != nil {
				m.releaseDB(entry)
				return 0, err
			}
			for rows.Next() {
				var ts int64
				var tid, tname, proto, fam, rmode, relay string
				var rounds, unavail, sent, succ, meanWCnt, p95Cnt int
				var minMs, meanWSum, maxMs, p95Sum, stdWSum float64
				var rawStatus any
				var histBlob []byte
				if err := rows.Scan(&ts, &tid, &tname, &proto, &fam, &rmode, &relay, &rounds, &unavail, &sent, &succ, &minMs, &meanWSum, &meanWCnt, &maxMs, &p95Sum, &p95Cnt, &stdWSum, &rawStatus, &histBlob); err != nil {
					_ = rows.Close()
					m.releaseDB(entry)
					return 0, err
				}
				diskD := makeDeltaFromDiskRollup(
					ts, tid, "", tname, proto, fam, rmode, relay, "",
					rounds, unavail, sent, succ, 0,
					minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum, rawStatus, histBlob,
				)
				k := rollupBucketKey{netTargetKey: diskD.meta.netTargetKey, bucketMs: ts}
				if md, hit := deltas[k]; hit {
					mergeNetRollupDeltaInto(&diskD, md)
					delete(deltas, k)
				}
				pushDelta(&diskD)
			}
			rerr := rows.Err()
			_ = rows.Close()
			m.releaseDB(entry)
			if rerr != nil {
				return 0, rerr
			}
		}
		if attempt < 3 && m.netCommitGen(sourceHostID) != gen0 {
			continue
		}
		for _, md := range deltas {
			pushDelta(md)
		}
		for _, it := range items {
			fn(it.key, it.ts, it.tid, it.tname, it.proto, it.fam, it.rmode, it.sent, it.succ, it.loss, it.meanMs, it.p95Ms, it.stdMs)
		}
		return len(items), nil
	}
	return 0, nil
}

func (m *MetricsStore) scanNetWindowRollup(
	ctx context.Context,
	sourceHostID, table, targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
	fn netWindowEmitFn,
) (int, error) {
	rel := filepath.Join("network", sourceHostID, "rollup.db")
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return 0, err
	}
	defer m.releaseDB(entry)

	var qb strings.Builder
	qb.WriteString(`SELECT r.bucket_ms, d.target_id, d.target_name, d.protocol, d.family, d.route_mode,
		r.rounds, r.unavail_rounds, r.sent_count, r.success_count, r.min_ms, r.mean_w_sum, r.mean_w_cnt, r.max_ms, r.p95_sum, r.p95_cnt, r.stddev_w_sum, r.last_status, r.hist_blob
		FROM `)
	if useRollupTimeIndex(table, fromMs, toMs, targetID != "") {
		qb.WriteString(table + ` r JOIN net_target_dict d ON d.tid = r.tid`)
	} else {
		qb.WriteString(`net_target_dict d CROSS JOIN ` + table + ` r ON r.tid = d.tid`)
	}
	qb.WriteString(` WHERE r.bucket_ms >= ? AND r.bucket_ms <= ? AND d.target_id NOT LIKE 'diag_%' AND r.unavail_rounds < r.rounds`)
	args := []any{alignRollupFromMs(fromMs, table), toMs}
	if targetID != "" {
		qb.WriteString(` AND d.target_id = ?`)
		args = append(args, targetID)
	}
	if protocol != "" {
		qb.WriteString(` AND d.protocol = ?`)
		args = append(args, protocol)
	}
	if family != "" {
		qb.WriteString(` AND d.family = ?`)
		args = append(args, family)
	}
	if routeMode != "" {
		qb.WriteString(` AND d.route_mode = ?`)
		args = append(args, routeMode)
	}
	rows, err := entry.db.QueryContext(ctx, qb.String(), args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	cnt := 0
	for rows.Next() {
		var ts int64
		var tid, tname, proto, fam, rmode string
		var rounds, unavail, sent, succ, meanWCnt, p95Cnt int
		var minMs, meanWSum, maxMs, p95Sum, stdWSum float64
		var rawStatus any
		var histBlob []byte
		if err := rows.Scan(&ts, &tid, &tname, &proto, &fam, &rmode, &rounds, &unavail, &sent, &succ, &minMs, &meanWSum, &meanWCnt, &maxMs, &p95Sum, &p95Cnt, &stdWSum, &rawStatus, &histBlob); err != nil {
			return cnt, err
		}
		s := buildNetSampleFromRollupOpts(
			sourceHostID, ts, tid, "", tname, proto, fam, rmode, "", "",
			rounds, unavail, sent, succ, 0,
			minMs, meanWSum, meanWCnt, maxMs, p95Sum, p95Cnt, stdWSum, rawStatus, histBlob, false,
		)
		key := tid + ":" + proto + ":" + fam + ":" + rmode
		fn(key, ts, tid, tname, proto, fam, rmode, s.SentCount, s.SuccessCount, s.LossPct, s.MeanMs, s.P95Ms, s.StdDevMs)
		cnt++
	}
	return cnt, rows.Err()
}

func (m *MetricsStore) scanNetWindowDay(
	ctx context.Context,
	rel, targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
	fn netWindowEmitFn,
) error {
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return err
	}
	defer m.releaseDB(entry)

	schema := detectNetRawSchema(entry)
	var qb strings.Builder
	args := make([]any, 0, 6)
	args = append(args, fromMs, toMs)

	if schema == netSchemaV2 {
		qb.WriteString(`SELECT r.ts_ms, d.target_id, d.target_name, d.protocol, d.family, d.route_mode,
			r.sent_count, r.success_count, r.loss_pct, r.mean_ms, r.p95_ms, r.stddev_ms
			FROM net_target_dict d CROSS JOIN net_raw_v2 r ON r.tid = d.tid
			WHERE r.ts_ms >= ? AND r.ts_ms <= ? AND d.target_id NOT LIKE 'diag_%' AND r.status_code != 3 AND r.status_code != 'icmp_unavailable'`)
		if targetID != "" {
			qb.WriteString(` AND d.target_id = ?`)
			args = append(args, targetID)
		}
		if protocol != "" {
			qb.WriteString(` AND d.protocol = ?`)
			args = append(args, protocol)
		}
		if family != "" {
			qb.WriteString(` AND d.family = ?`)
			args = append(args, family)
		}
		if routeMode != "" {
			qb.WriteString(` AND d.route_mode = ?`)
			args = append(args, routeMode)
		}
	} else {
		qb.WriteString(`SELECT ts_ms, target_id, target_name, protocol, family, route_mode, sent_count, success_count, loss_pct, mean_ms, p95_ms, stddev_ms
			FROM net_raw WHERE ts_ms >= ? AND ts_ms <= ? AND target_id NOT LIKE 'diag_%' AND status_code != 'icmp_unavailable'`)
		if targetID != "" {
			qb.WriteString(` AND target_id = ?`)
			args = append(args, targetID)
		}
		if protocol != "" {
			qb.WriteString(` AND protocol = ?`)
			args = append(args, protocol)
		}
		if family != "" {
			qb.WriteString(` AND family = ?`)
			args = append(args, family)
		}
		if routeMode != "" {
			qb.WriteString(` AND route_mode = ?`)
			args = append(args, routeMode)
		}
	}
	rows, err := entry.db.QueryContext(ctx, qb.String(), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var ts int64
		var tid, tname, proto, fam, rmode string
		var sent, succ int
		var loss, meanMs, p95Ms, stdMs float64
		if err := rows.Scan(&ts, &tid, &tname, &proto, &fam, &rmode, &sent, &succ, &loss, &meanMs, &p95Ms, &stdMs); err != nil {
			return err
		}
		key := tid + ":" + proto + ":" + fam + ":" + rmode
		fn(key, ts, tid, tname, proto, fam, rmode, sent, succ, loss, meanMs, p95Ms, stdMs)
	}
	return rows.Err()
}

func (m *MetricsStore) pruneNetRollupDB(rel string, m5Cutoff, h1Cutoff int64) {
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return
	}
	defer m.releaseDB(entry)
	var deleted int64
	if res, err := entry.db.Exec(`DELETE FROM net_rollup_5m WHERE bucket_ms < ?`, m5Cutoff); err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
		}
	}
	if res, err := entry.db.Exec(`DELETE FROM net_rollup_1h WHERE bucket_ms < ?`, h1Cutoff); err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
		}
	}
	if deleted > 0 {
		_, _ = entry.db.Exec(`PRAGMA incremental_vacuum(256)`)
		_, _ = entry.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	}
}
