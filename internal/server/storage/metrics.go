package storage

import (
	"container/list"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"hostmoon/pkg/model"
)

// ErrShardPurging 表示目标分片或主机目录正处于物理删除屏障中，禁止重新打开新句柄（G3）。
var ErrShardPurging = errors.New("metrics shard is currently being purged")

const (
	maxClockSkewMs            int64 = 5 * 60 * 1000    // 允许的 Agent 样本最大时钟偏差：±5 分钟（O-16）
	maxBillingGapMs           int64 = 24 * 3600 * 1000 // 断连期间允许按单调计数器分摊流量的最大跨度：24 小时（O-17）
	billingMinuteMs           int64 = 60 * 1000
	billingBucketMs           int64 = 5 * billingMinuteMs // 5 分钟计费桶
	billingBucketS                  = 300.0               // 固定 300s 桶算 95th，防短桶突发放大
	hostExtraWriteStepMs      int64 = 60 * 1000           // host_raw.extra_json(partitions+nics) 低频落盘间隔：60 秒（单日瘦身 ~55%）
	defaultMaxOpenDBs               = 1024                // 默认 LRU 分片句柄上限，减少页缓存颠簸
	metricsFlushInterval            = 25 * time.Second    // 内存写缓冲定时合并刷盘间隔（15s~30s）
	hostFlushMaxRows                = 64                  // 单主机写缓冲行数阈值（达到即刷盘）
	netFlushMaxRows                 = 256                 // 单源主机网络探测写缓冲行数阈值（达到即刷盘）
	hostExtraColdLookbackMs         = 30 * 60 * 1000      // 冷启动回溯 extra_json 的有界时间窗（30 分钟），避免无明细节点扫穿整日分片
	evictCloseWorkers               = 2                   // LRU 淘汰分片异步 checkpoint/Close 后台 worker 数
	evictCloseQueueSize             = 128                 // LRU 淘汰异步队列容量（溢出时回退同步关闭防阻塞死锁）
	netRollupMaxAge                 = 2 * time.Minute     // 网络未封口 Rollup 桶内存 write-behind 最长滞留时间
	netRollupHostMaxEntries         = 4096                // 单源主机网络 Rollup 缓冲条目上限
	netRollupGlobalMaxEntries       = 32768               // 全局网络 Rollup 缓冲条目上限
)

// MetricsStore 实现按主机物理日分片的轻量时序引擎（含引用计数 LRU 句柄池、内存批写缓冲、三级降采样、账单 95th 与安全物理回收）。
type MetricsStore struct {
	hostIngest, netIngest                  map[string]model.StoreIngestCounters // guarded by the respective buffer mutex
	baseDir                                string
	rawKeepDays                            int
	maxOpenDBs                             int
	shardOpens, shardEvictions, shardWaits uint64           // protected by mu
	nowFn                                  func() time.Time // 默认 time.Now，测试可注入时钟验证保留期与跨断连计费

	mu              sync.Mutex
	cond            *sync.Cond
	lru             *list.List
	handles         map[string]*dbEntry
	purgingKeys     map[string]int        // 分片物理删除屏障：清理排空+unlink 全周期禁止 acquireDB 重开同路径（G3）
	purgingPrefixes map[string]int        // 整机目录物理删除屏障（G3）
	inflightOpens   map[string]int        // 正在锁外执行 sql.Open/DDL 的路径计数，删除屏障必须等待其归零（G3）
	drainingHandles map[string][]*dbEntry // 已摘除但仍在排空 refs>0 或异步关闭中的句柄，重叠清理者与重开者共享等待（G3 / B12）
	evictCh         chan *dbEntry
	evictWG         sync.WaitGroup
	evictOnce       sync.Once
	evictClosed     bool // 受 m.mu 保护，Close() 置 true 后不再向 evictCh 投递
	latestMu        sync.RWMutex
	latest          map[string]model.HostMetricSample // 内存热缓存，供总览页亚毫秒返回
	lastExtraWrite  map[string]int64                  // 每主机最近一次将 extra_json 写入 host_raw 的时间戳（受 latestMu 保护）

	hostWriteLocks [64]sync.Mutex // 按 hostID 哈希分片锁：串行化同主机「读游标→SQL提交→发布游标」全过程，根除并发重复计费（G9）

	// 按主机内存写缓冲（锁顺序严格约束：hostWriteLock/netWriteLock -> hostBufMu/netBufMu -> latestMu -> m.mu）
	hostBufMu             sync.Mutex
	hostPending           map[string][]model.HostMetricSample
	hostFlushing          map[string]int                      // 在途 flush 计数
	hostFlushingBatch     map[string][]model.HostMetricSample // B9：在途写盘批次不可变快照，供无 flush 读路径合并
	hostRollupCommitGen   map[string]uint64                   // B9：rollup.db 提交代次（配合快照校验杜绝读合并重复累加）
	hostCommittedPrev     map[string]prevNetCounter           // B9：与 hostRollupCommitGen 严格对齐的最近已落盘网卡计数器游标
	netBufMu              sync.Mutex
	netPending            map[string][]model.NetProbeSample
	netFlushing           map[string]int                    // 在途 flush 计数
	netFlushingBatch      map[string][]model.NetProbeSample // B9：在途 raw 写盘批次不可变快照，供无 flush 读路径合并
	netRollupPending      map[string]*hostNetRollupBuf      // B11：活跃未封口 5m/1h 网络 Rollup 内存 write-behind delta 缓冲
	netRollupFlushing     map[string]*hostNetRollupBuf      // B11：正在落盘中的网络 Rollup delta 快照
	netRollupCommitGen    map[string]uint64                 // B9/B11：network rollup.db 提交代次
	netRollupTotalEntries int                               // B11：全局 netRollupPending 桶条目总数

	billingCache map[string]cachedBillingSummary // hostBufMu 保护，与已落盘游标一起发布
	usage        diskUsageCache

	// 跨句柄淘汰持久化的分片不变 schema/元数据探测状态（在 beginPurgeKey/beginPurgePrefix 屏障内清理）
	hostRollupSchemaChecked sync.Map // relPath -> struct{}
	netSchemaCache          sync.Map // relPath -> uint32 (netSchemaV1/netSchemaV2)
	netV2NullableCache      sync.Map // relPath -> uint32 (netV2NullNotNull/netV2NullNullable)
	netRollupReadyCache     sync.Map // relPath -> struct{} (完成标记与新版逐日核对均已提交)
	netRollupLiveSinceSet   sync.Map // relPath -> struct{} (live_since_ms 行已落盘)
	netRollupRecoveredCache sync.Map // sourceHostID -> struct{} (启动后已完成一次水位崩溃恢复检查)

	netWriteGen      atomic.Uint64 // 网络探测样本写入代数，每次 WriteNetProbeSamples 成功递增
	hostNetWriteGen  sync.Map      // string(sourceHostID) -> *atomic.Uint64
	hostFlushTxCount atomic.Uint64 // 主机指标实际提交的 SQLite 事务计数（供单测与基准观测）
	netFlushTxCount  atomic.Uint64 // 网络探测实际提交的 SQLite 事务计数（供单测与基准观测）

	stopCh      chan struct{}
	closeOnce   sync.Once
	closed      atomic.Bool
	bgFlushOnce sync.Once
	bgWG        sync.WaitGroup
}

type dbEntry struct {
	key             string
	store           *MetricsStore
	db              *sql.DB
	refs            int
	closing         bool
	closed          bool
	skipCheckpoint  bool // purge 路径置 true，避免删除前做无意义 WAL checkpoint
	elem            *list.Element
	netSchema       atomic.Uint32 // 缓存网络日分片表格式：0=unknown, 1=v1(net_raw), 2=v2(net_raw_v2)
	netRollupSchema bool          // 在 netWriteLock 内确认本句柄已完成两级聚合表初始化
	netV2Nullable   atomic.Uint32 // 缓存 net_raw_v2 dns/tcp/tls/relay_q 是否允许 NULL：0=unknown, 1=not_null, 2=nullable

	dictMu    sync.Mutex
	dictCache map[netTargetKey]netDictEntry // 持久缓存 net_target_dict，仅元数据真变化才 UPDATE
}

// OpenMetricsStore 初始化按主机隔离的轻量分片存储引擎。
func OpenMetricsStore(dataDir string, rawKeepDays, maxOpenDBs int) (*MetricsStore, error) {
	base := filepath.Join(dataDir, "metrics")
	if err := os.MkdirAll(filepath.Join(base, "hosts"), 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(base, "network"), 0o700); err != nil {
		return nil, err
	}
	if rawKeepDays <= 0 {
		rawKeepDays = 7
	}
	if maxOpenDBs <= 0 {
		maxOpenDBs = defaultMaxOpenDBs
	}
	ms := &MetricsStore{
		baseDir:         base,
		rawKeepDays:     rawKeepDays,
		maxOpenDBs:      maxOpenDBs,
		nowFn:           time.Now,
		lru:             list.New(),
		handles:         make(map[string]*dbEntry),
		purgingKeys:     make(map[string]int),
		purgingPrefixes: make(map[string]int),
		inflightOpens:   make(map[string]int),
		drainingHandles: make(map[string][]*dbEntry),
		evictCh:         make(chan *dbEntry, evictCloseQueueSize),
		latest:          make(map[string]model.HostMetricSample),
		lastExtraWrite:  make(map[string]int64),
		hostIngest:      make(map[string]model.StoreIngestCounters), netIngest: make(map[string]model.StoreIngestCounters),
		hostPending:         make(map[string][]model.HostMetricSample),
		hostFlushing:        make(map[string]int),
		hostFlushingBatch:   make(map[string][]model.HostMetricSample),
		hostRollupCommitGen: make(map[string]uint64),
		hostCommittedPrev:   make(map[string]prevNetCounter),
		netPending:          make(map[string][]model.NetProbeSample),
		netFlushing:         make(map[string]int),
		netFlushingBatch:    make(map[string][]model.NetProbeSample),
		netRollupPending:    make(map[string]*hostNetRollupBuf),
		netRollupFlushing:   make(map[string]*hostNetRollupBuf),
		netRollupCommitGen:  make(map[string]uint64),
		billingCache:        make(map[string]cachedBillingSummary),
		stopCh:              make(chan struct{}),
	}
	ms.cond = sync.NewCond(&ms.mu)
	ms.usage.wake = make(chan struct{}, 1)
	ms.bgWG.Add(1)
	go ms.refreshDiskUsage()
	// 启动一次性后台异步历史分片 WAL 截断（仅处理 day < today 且存在非空 -wal 的旧分片；使用系统时钟避免与测试注入 nowFn 竞态）
	ms.bgWG.Add(1)
	go func() {
		defer ms.bgWG.Done()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-ms.stopCh:
				cancel()
			case <-done:
			}
		}()
		ms.checkpointHistoricalWALsForDay(ctx, time.Now().UTC().Format("20060102"))
	}()
	return ms, nil
}

func (m *MetricsStore) ensureFlushWorker() {
	if m.closed.Load() {
		return
	}
	m.bgFlushOnce.Do(func() {
		m.bgWG.Add(1)
		go func() {
			defer m.bgWG.Done()
			tk := time.NewTicker(metricsFlushInterval)
			defer tk.Stop()
			for {
				select {
				case <-m.stopCh:
					return
				case <-tk.C:
					if err := m.flushAllInternal(false); err != nil {
						log.Printf("[storage] periodic flush: %v", err)
					}
				}
			}
		}()
	})
}

// hasShard 先查内存 LRU handles 再回退 os.Stat，消除热路径高频无效 stat syscall。
func (m *MetricsStore) hasShard(relPath string) bool {
	m.mu.Lock()
	e, ok := m.handles[relPath]
	hit := ok && !e.closing
	m.mu.Unlock()
	if hit {
		return true
	}
	_, err := os.Stat(filepath.Join(m.baseDir, relPath))
	return err == nil
}

func isHistoricalRawShard(relPath, todayUTC string) bool {
	base := filepath.Base(relPath)
	if !strings.HasPrefix(base, "raw_") || !strings.HasSuffix(base, ".db") {
		return false
	}
	day := strings.TrimSuffix(strings.TrimPrefix(base, "raw_"), ".db")
	return len(day) == 8 && day < todayUTC
}

func closeEntryWithOptionalCheckpoint(e *dbEntry, todayUTC string, skipCheckpoint bool) {
	if e == nil || e.db == nil {
		return
	}
	if !skipCheckpoint && todayUTC != "" && isHistoricalRawShard(e.key, todayUTC) {
		_, _ = e.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	_ = e.db.Close()
}

// CheckpointHistoricalWALs 对所有 day < today 且存在非空 -wal 文件的历史原始日分片执行 PRAGMA wal_checkpoint(TRUNCATE)，
// 回收遗留 WAL 磁盘空间；无 -wal 或空 -wal 的分片直接跳过不打开句柄。
func (m *MetricsStore) CheckpointHistoricalWALs(ctx context.Context) (int, int64) {
	if ctx == nil {
		ctx = context.Background()
	}
	return m.checkpointHistoricalWALsForDay(ctx, m.nowUTC().Format("20060102"))
}

func (m *MetricsStore) checkpointHistoricalWALsForDay(ctx context.Context, todayUTC string) (int, int64) {
	var totalFiles int
	var totalReclaimed int64
	for _, group := range []string{"hosts", "network"} {
		groupDir := filepath.Join(m.baseDir, group)
		hosts, err := os.ReadDir(groupDir)
		if err != nil {
			continue
		}
		for _, he := range hosts {
			if ctx != nil && ctx.Err() != nil {
				return totalFiles, totalReclaimed
			}
			if !he.IsDir() || !model.ValidID(he.Name()) {
				continue
			}
			f, b := m.checkpointHistoricalWALsInDir(ctx, filepath.Join(group, he.Name()), todayUTC)
			totalFiles += f
			totalReclaimed += b
		}
	}
	return totalFiles, totalReclaimed
}

func (m *MetricsStore) checkpointHistoricalWALsInDir(ctx context.Context, relDir, todayUTC string) (int, int64) {
	fullDir := filepath.Join(m.baseDir, relDir)
	entries, err := os.ReadDir(fullDir)
	if err != nil {
		return 0, 0
	}
	var files int
	var reclaimed int64
	for _, e := range entries {
		if ctx != nil && ctx.Err() != nil {
			return files, reclaimed
		}
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "raw_") || !strings.HasSuffix(name, ".db-wal") {
			continue
		}
		dbName := strings.TrimSuffix(name, "-wal")
		day := strings.TrimSuffix(strings.TrimPrefix(dbName, "raw_"), ".db")
		if len(day) != 8 || day >= todayUTC {
			continue
		}
		walPath := filepath.Join(fullDir, name)
		beforeInfo, serr := os.Stat(walPath)
		if serr != nil || beforeInfo.Size() == 0 {
			continue
		}
		relDB := filepath.Join(relDir, dbName)
		if _, derr := os.Stat(filepath.Join(fullDir, dbName)); derr != nil {
			continue
		}
		entry, aerr := m.acquireDB(relDB, "", false)
		if aerr != nil {
			continue
		}
		_, cerr := entry.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
		m.releaseDB(entry)
		if cerr == nil {
			files++
			var afterSz int64
			if info, aerr := os.Stat(walPath); aerr == nil {
				afterSz = info.Size()
			}
			if beforeInfo.Size() > afterSz {
				reclaimed += beforeInfo.Size() - afterSz
			}
		}
	}
	return files, reclaimed
}

func (m *MetricsStore) decInflightLocked(relPath string) {
	if m.inflightOpens[relPath] <= 1 {
		delete(m.inflightOpens, relPath)
		m.cond.Broadcast()
	} else {
		m.inflightOpens[relPath]--
	}
}

func (m *MetricsStore) pruneDrainingLocked(key string) {
	list := m.drainingHandles[key]
	if len(list) == 0 {
		return
	}
	keep := list[:0]
	for _, e := range list {
		if !e.closed {
			keep = append(keep, e)
		}
	}
	if len(keep) == 0 {
		delete(m.drainingHandles, key)
	} else {
		m.drainingHandles[key] = keep
	}
}

func (m *MetricsStore) hostWriteLock(hostID string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(hostID))
	return &m.hostWriteLocks[h.Sum32()%uint32(len(m.hostWriteLocks))]
}

func (m *MetricsStore) isPurgingLocked(relPath string) bool {
	if m.purgingKeys[relPath] > 0 {
		return true
	}
	for pfx, cnt := range m.purgingPrefixes {
		if cnt > 0 && strings.HasPrefix(relPath, pfx) {
			return true
		}
	}
	return false
}

func (m *MetricsStore) nowUTC() time.Time {
	if m.nowFn != nil {
		return m.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Close 停止后台任务、强制刷空全部内存写缓冲，等待活跃借用归还并安全关闭全部已打开的分片句柄（历史分片自动截断 WAL）。
func (m *MetricsStore) Close() {
	m.closeOnce.Do(func() {
		m.closed.Store(true)
		if m.stopCh != nil {
			close(m.stopCh)
		}
		m.bgWG.Wait()
		if err := m.FlushAll(); err != nil {
			log.Printf("[storage] final flush: %v", err)
		}

		todayUTC := m.nowUTC().Format("20060102")
		m.mu.Lock()
		var toClose []*dbEntry
		var toWait []*dbEntry
		for k, e := range m.handles {
			delete(m.handles, k)
			if e.elem != nil {
				m.lru.Remove(e.elem)
				e.elem = nil
			}
			e.closing = true
			if e.refs == 0 {
				e.closed = true
				toClose = append(toClose, e)
			} else {
				toWait = append(toWait, e)
			}
		}
		m.lru.Init()
		m.mu.Unlock()

		for _, e := range toClose {
			closeEntryWithOptionalCheckpoint(e, todayUTC, e.skipCheckpoint)
		}

		if len(toWait) > 0 {
			m.mu.Lock()
			for _, e := range toWait {
				for !e.closed {
					m.cond.Wait()
				}
			}
			m.mu.Unlock()
		}

		// B12：停止并排空后台 LRU 淘汰分片的异步 checkpoint/Close worker
		m.mu.Lock()
		if !m.evictClosed {
			m.evictClosed = true
			if m.evictCh != nil {
				close(m.evictCh)
			}
		}
		m.mu.Unlock()
		m.evictWG.Wait()
	})
}

// acquireDB 借用指定相对路径的分片句柄（refs++）；调用方必须配对 defer m.releaseDB(entry)。
// 引用计数确保任何 LRU 淘汰或保留期清理绝不会在活跃查询/写入中途关闭句柄（根治 P0-10 & O-10）。
type ShardCacheStats struct {
	Limit      int    `json:"limit"`
	Active     int    `json:"active"`
	Opens      uint64 `json:"opens"`
	Evictions  uint64 `json:"evictions"`
	DrainWaits uint64 `json:"drain_waits"`
}

func (m *MetricsStore) ShardCacheStats() ShardCacheStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return ShardCacheStats{Limit: m.maxOpenDBs, Active: len(m.handles), Opens: m.shardOpens, Evictions: m.shardEvictions, DrainWaits: m.shardWaits}
}

func (m *MetricsStore) acquireDB(relPath string, initDDL string, ensureRollup bool) (*dbEntry, error) {
	m.mu.Lock()
	for {
		if m.isPurgingLocked(relPath) {
			m.mu.Unlock()
			return nil, ErrShardPurging
		}
		if e, ok := m.handles[relPath]; ok && !e.closing {
			e.refs++
			if e.elem != nil {
				m.lru.MoveToFront(e.elem)
			}
			m.mu.Unlock()
			return e, nil
		}
		// 同分片只允许一个打开者，避免首批读取在建表事务完成之前拿到空库。
		m.pruneDrainingLocked(relPath)
		if len(m.drainingHandles[relPath]) == 0 && m.inflightOpens[relPath] == 0 {
			break
		}
		m.shardWaits++
		m.cond.Wait()
	}
	// G3：在释放锁执行 sql.Open/DDL 之前登记 opener，确保并发清理者等待此 opener 完全结束后才执行 unlink
	m.inflightOpens[relPath]++
	m.mu.Unlock()

	openAccounted := false
	defer func() {
		if !openAccounted {
			m.mu.Lock()
			m.decInflightLocked(relPath)
			m.mu.Unlock()
		}
	}()

	fullPath := filepath.Join(m.baseDir, relPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=cache_size(-1024)&_pragma=mmap_size(16777216)&_pragma=temp_store(MEMORY)&_pragma=wal_autocheckpoint(4000)&_pragma=journal_size_limit(4194304)&_txlock=immediate",
		fullPath,
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(2)
	if initDDL != "" {
		if _, err := db.Exec(initDDL); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("init shard %s: %w", relPath, err)
		}
	}
	if ensureRollup {
		if _, checked := m.hostRollupSchemaChecked.Load(relPath); !checked {
			ready, err := ensureHostRollupSchema(db)
			if err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("migrate rollup shard %s: %w", relPath, err)
			}
			if ready {
				m.hostRollupSchemaChecked.Store(relPath, struct{}{})
			}
		}
	}

	m.mu.Lock()
	// 二次屏障检查：若打开期间目标分片已进入物理删除屏障，先彻底 Close(db) 后再由 defer 归零 inflightOpens 唤醒清理者（G3）
	if m.isPurgingLocked(relPath) {
		m.mu.Unlock()
		_ = db.Close()
		return nil, ErrShardPurging
	}
	entry := &dbEntry{key: relPath, store: m, db: db, refs: 1, netRollupSchema: initDDL == netRollupDDL}
	entry.elem = m.lru.PushFront(entry)
	m.handles[relPath] = entry
	m.shardOpens++
	m.decInflightLocked(relPath)
	openAccounted = true
	toClose := m.evictIdleLocked()
	m.mu.Unlock()

	m.closeEvicted(toClose)
	return entry, nil
}

// releaseDB 归还分片句柄引用；若该句柄已被标记关闭且 refs 归零，则在锁外关闭并唤醒等待者。
func (m *MetricsStore) releaseDB(e *dbEntry) {
	if e == nil {
		return
	}
	var closeSelf bool
	var skipCP bool
	var evicted []*dbEntry

	m.mu.Lock()
	e.refs--
	if e.refs == 0 && e.closing && !e.closed {
		closeSelf = true
		skipCP = e.skipCheckpoint
	}
	if e.refs == 0 && !e.closing && m.lru.Len() > m.maxOpenDBs {
		evicted = m.evictIdleLocked()
	}
	m.mu.Unlock()

	m.closeEvicted(evicted)
	if closeSelf {
		closeEntryWithOptionalCheckpoint(e, time.Now().UTC().Format("20060102"), skipCP)
		m.mu.Lock()
		e.closed = true
		m.pruneDrainingLocked(e.key)
		m.cond.Broadcast()
		m.mu.Unlock()
	}
}

// evictIdleLocked 从 LRU 尾部向前扫描，仅淘汰 refs == 0 的空闲句柄（绝不关闭 refs > 0 的活跃句柄）；
// G3：将待关闭的淘汰句柄先登记入 drainingHandles（保持 closed=false），直到 closeEvicted 真正 Close 完成后才注销并唤醒删除屏障。
func (m *MetricsStore) evictIdleLocked() []*dbEntry {
	var toClose []*dbEntry
	if m.lru.Len() <= m.maxOpenDBs {
		return nil
	}
	for el := m.lru.Back(); el != nil && m.lru.Len() > m.maxOpenDBs; {
		prev := el.Prev()
		e := el.Value.(*dbEntry)
		if e.refs == 0 {
			m.lru.Remove(el)
			e.elem = nil
			delete(m.handles, e.key)
			m.shardEvictions++
			e.closing = true
			m.drainingHandles[e.key] = append(m.drainingHandles[e.key], e)
			toClose = append(toClose, e)
		}
		el = prev
	}
	return toClose
}

func (m *MetricsStore) ensureEvictWorkersLocked() {
	if m.evictCh == nil {
		m.evictCh = make(chan *dbEntry, evictCloseQueueSize)
	}
	ch := m.evictCh
	m.evictOnce.Do(func() {
		m.evictWG.Add(evictCloseWorkers)
		for i := 0; i < evictCloseWorkers; i++ {
			go func() {
				defer m.evictWG.Done()
				for ev := range ch {
					m.finishCloseEvictedEntry(ev)
				}
			}()
		}
	})
}

func (m *MetricsStore) finishCloseEvictedEntry(ev *dbEntry) {
	if ev == nil {
		return
	}
	m.mu.Lock()
	skipCP := ev.skipCheckpoint
	m.mu.Unlock()
	closeEntryWithOptionalCheckpoint(ev, time.Now().UTC().Format("20060102"), skipCP)
	m.mu.Lock()
	ev.closed = true
	m.pruneDrainingLocked(ev.key)
	m.cond.Broadcast()
	m.mu.Unlock()
}

// closeEvicted 将 LRU 淘汰句柄投递至低并发后台协程执行可选历史 WAL checkpoint 与 Close（队列满或已关闭时同步回退，杜绝阻塞与死锁）。
// 完成后才标记 closed=true、移出 drainingHandles 并唤醒等待清理者或重开同路径的 acquireDB（G3 / B12）。
func (m *MetricsStore) closeEvicted(evicted []*dbEntry) {
	if len(evicted) == 0 {
		return
	}
	var syncFallback []*dbEntry
	m.mu.Lock()
	if m.evictClosed {
		syncFallback = evicted
	} else {
		m.ensureEvictWorkersLocked()
		for _, ev := range evicted {
			select {
			case m.evictCh <- ev:
			default:
				syncFallback = append(syncFallback, ev)
			}
		}
	}
	m.mu.Unlock()
	for _, ev := range syncFallback {
		m.finishCloseEvictedEntry(ev)
	}
}

// beginPurgeKey 在互斥锁内登记单分片物理删除屏障，并原子摘除、排空关闭已有句柄及全部锁外 opener；
// 多个重叠清理者（含相交前缀）共享等待最后一个读者与 opener 完全退出后才返回执行 unlink（G3）。
func (m *MetricsStore) beginPurgeKey(relPath string) {
	m.mu.Lock()
	m.purgingKeys[relPath]++
	var toClose *dbEntry
	if e, ok := m.handles[relPath]; ok {
		delete(m.handles, relPath)
		if e.elem != nil {
			m.lru.Remove(e.elem)
			e.elem = nil
		}
		e.closing = true
		e.skipCheckpoint = true
		if e.refs == 0 {
			toClose = e
		} else {
			m.drainingHandles[relPath] = append(m.drainingHandles[relPath], e)
		}
	}
	if toClose != nil {
		// 先在 drainingHandles 登记等待，防止第二个重叠清理者在 toClose.db.Close() 完成前提前返回
		m.drainingHandles[relPath] = append(m.drainingHandles[relPath], toClose)
		m.mu.Unlock()
		_ = toClose.db.Close()
		m.mu.Lock()
		toClose.closed = true
		m.pruneDrainingLocked(relPath)
		m.cond.Broadcast()
	}
	for _, de := range m.drainingHandles[relPath] {
		de.skipCheckpoint = true
	}
	for {
		m.pruneDrainingLocked(relPath)
		if len(m.drainingHandles[relPath]) == 0 && m.inflightOpens[relPath] == 0 {
			break
		}
		m.cond.Wait()
	}
	m.mu.Unlock()
	m.clearShardMetaCache(relPath)
}

func (m *MetricsStore) clearShardMetaCache(relPath string) {
	m.hostRollupSchemaChecked.Delete(relPath)
	m.netSchemaCache.Delete(relPath)
	m.netV2NullableCache.Delete(relPath)
	m.netRollupReadyCache.Delete(relPath)
	m.netRollupLiveSinceSet.Delete(relPath)
}

func deleteSyncMapPrefix(sm *sync.Map, prefix string) {
	sm.Range(func(k, _ any) bool {
		if s, ok := k.(string); ok && strings.HasPrefix(s, prefix) {
			sm.Delete(k)
		}
		return true
	})
}

func (m *MetricsStore) clearShardMetaCachePrefix(prefix string) {
	deleteSyncMapPrefix(&m.hostRollupSchemaChecked, prefix)
	deleteSyncMapPrefix(&m.netSchemaCache, prefix)
	deleteSyncMapPrefix(&m.netV2NullableCache, prefix)
	deleteSyncMapPrefix(&m.netRollupReadyCache, prefix)
	deleteSyncMapPrefix(&m.netRollupLiveSinceSet, prefix)
}

func (m *MetricsStore) endPurgeKey(relPath string) {
	m.mu.Lock()
	if m.purgingKeys[relPath] <= 1 {
		delete(m.purgingKeys, relPath)
	} else {
		m.purgingKeys[relPath]--
	}
	m.mu.Unlock()
}

// beginPurgePrefix 在互斥锁内登记整机目录前缀物理删除屏障，并原子摘除、共享等待前缀下全部读者与锁外 opener 排空（G3）。
func (m *MetricsStore) beginPurgePrefix(prefix string) {
	m.mu.Lock()
	m.purgingPrefixes[prefix]++
	var toClose []*dbEntry
	for k, e := range m.handles {
		if strings.HasPrefix(k, prefix) {
			delete(m.handles, k)
			if e.elem != nil {
				m.lru.Remove(e.elem)
				e.elem = nil
			}
			e.closing = true
			e.skipCheckpoint = true
			m.drainingHandles[k] = append(m.drainingHandles[k], e)
			if e.refs == 0 {
				toClose = append(toClose, e)
			}
		}
	}
	if len(toClose) > 0 {
		m.mu.Unlock()
		for _, e := range toClose {
			_ = e.db.Close()
		}
		m.mu.Lock()
		for _, e := range toClose {
			e.closed = true
			m.pruneDrainingLocked(e.key)
		}
		m.cond.Broadcast()
	}
	for k, list := range m.drainingHandles {
		if strings.HasPrefix(k, prefix) {
			for _, de := range list {
				de.skipCheckpoint = true
			}
		}
	}
	for {
		busy := false
		for k := range m.drainingHandles {
			if strings.HasPrefix(k, prefix) {
				m.pruneDrainingLocked(k)
				if len(m.drainingHandles[k]) > 0 {
					busy = true
					break
				}
			}
		}
		if !busy {
			for k, cnt := range m.inflightOpens {
				if cnt > 0 && strings.HasPrefix(k, prefix) {
					busy = true
					break
				}
			}
		}
		if !busy {
			break
		}
		m.cond.Wait()
	}
	m.mu.Unlock()
	m.clearShardMetaCachePrefix(prefix)
}

func (m *MetricsStore) endPurgePrefix(prefix string) {
	m.mu.Lock()
	if m.purgingPrefixes[prefix] <= 1 {
		delete(m.purgingPrefixes, prefix)
	} else {
		m.purgingPrefixes[prefix]--
	}
	m.mu.Unlock()
}

const hostRawDDL = `
CREATE TABLE IF NOT EXISTS host_raw (
	ts_ms INTEGER PRIMARY KEY,
	cpu_used REAL, cpu_user REAL, cpu_sys REAL, cpu_iowait REAL, cpu_irq REAL, cpu_other REAL, cpu_idle REAL,
	load1 REAL, load5 REAL, load15 REAL, uptime_sec INTEGER,
	mem_total INTEGER, mem_used INTEGER, mem_cache INTEGER, mem_free INTEGER, mem_avail INTEGER, mem_used_pct REAL,
	swap_total INTEGER, swap_used INTEGER,
	disk_total INTEGER, disk_used INTEGER, disk_avail INTEGER, disk_read_bps REAL, disk_write_bps REAL, disk_io_util REAL,
	net_rx_bps REAL, net_tx_bps REAL, net_rx_total INTEGER, net_tx_total INTEGER,
	tcp_estab INTEGER, tcp_tw INTEGER, tcp_retrans REAL, tcp_in REAL, tcp_out REAL, tcp_drops REAL, sockets_used INTEGER, udp_inuse INTEGER,
	health_score REAL, health_cov REAL,
	extra_json TEXT DEFAULT ''
);`

var hostRollupDDL = `
PRAGMA auto_vacuum = INCREMENTAL;
CREATE TABLE IF NOT EXISTS host_rollup_1m ` + hostRollupSchema + `
CREATE TABLE IF NOT EXISTS host_rollup_1h ` + hostRollupSchema + billingDDL

const billingDDL = `
CREATE TABLE IF NOT EXISTS billing_5m (
	bucket_ms INTEGER PRIMARY KEY,
	rx_bytes INTEGER NOT NULL DEFAULT 0,
	tx_bytes INTEGER NOT NULL DEFAULT 0,
	covered_ms INTEGER NOT NULL DEFAULT 0,
	samples INTEGER NOT NULL DEFAULT 0,
	incomplete_intervals INTEGER NOT NULL DEFAULT 0
);`

// WriteHostMetrics 批量写入主机指标至按主机隔离的内存写缓冲，并立即刷新内存 latest 热缓存；
// 后台每 25s 或单主机缓冲达到 hostFlushMaxRows(64) 时合并为单事务落盘（host_raw + 内存聚合后的 1m/1h Rollup 与 billing_5m）。
func (m *MetricsStore) WriteHostMetrics(hostID string, samples []model.HostMetricSample) error {
	if len(samples) == 0 {
		return nil
	}
	if err := model.SafeHostID(hostID); err != nil {
		return err
	}

	// G3/G9：按 hostID 分片互斥锁全程串行化，杜绝并发重复计费及与整机全清的撕裂状态。
	hwLock := m.hostWriteLock(hostID)
	hwLock.Lock()
	defer hwLock.Unlock()

	prefix := filepath.Join("hosts", hostID) + string(filepath.Separator)
	m.mu.Lock()
	purging := m.isPurgingLocked(prefix)
	m.mu.Unlock()
	if purging {
		return ErrShardPurging
	}

	nowMs := m.nowUTC().UnixMilli()
	norm := make([]model.HostMetricSample, len(samples))
	for i, s := range samples {
		if s.TimestampMs <= 0 || absInt64(s.TimestampMs-nowMs) > maxClockSkewMs {
			s.TimestampMs = nowMs
		}
		norm[i] = s
	}

	// 立即更新内存热缓存，保证 GetLatestHostMetric 亚毫秒返回且无需触发提前 flush
	m.latestMu.Lock()
	for _, s := range norm {
		if cur, ok := m.latest[hostID]; !ok || s.TimestampMs >= cur.TimestampMs {
			m.latest[hostID] = s
		}
	}
	m.latestMu.Unlock()

	m.hostBufMu.Lock()
	buf := append(m.hostPending[hostID], norm...)
	m.hostPending[hostID] = buf
	st := m.hostIngest[hostID]
	st.ReceivedRows += uint64(len(samples))
	st.LastReceivedMs = nowMs
	m.hostIngest[hostID] = st
	shouldFlush := len(buf) >= hostFlushMaxRows || m.closed.Load()
	m.hostBufMu.Unlock()

	if shouldFlush {
		return m.flushHostMetricsLocked(hostID)
	}
	m.ensureFlushWorker()
	return nil
}

// FlushHostMetrics 强制将指定主机的内存指标写缓冲刷入 SQLite（无待写且无在途 flush 时零锁竞争快速返回）。
func (m *MetricsStore) FlushHostMetrics(hostID string) error {
	if hostID == "" {
		return nil
	}
	m.hostBufMu.Lock()
	has := len(m.hostPending[hostID]) > 0 || m.hostFlushing[hostID] > 0
	m.hostBufMu.Unlock()
	if !has {
		return nil
	}
	hwLock := m.hostWriteLock(hostID)
	hwLock.Lock()
	defer hwLock.Unlock()
	return m.flushHostMetricsLocked(hostID)
}

// FlushAll 强制将全部主机与网络探测内存写缓冲（含网络未封口 Rollup 缓冲）并行落盘（受控 worker pool，含等待在途 flush 完成）。
func (m *MetricsStore) FlushAll() error {
	return m.flushAllInternal(true)
}

func (m *MetricsStore) flushAllInternal(forceRollup bool) error {
	type flushTask struct {
		isNet  bool
		hostID string
	}
	var tasks []flushTask
	nowMs := m.nowUTC().UnixMilli()
	nowWall := time.Now()

	m.hostBufMu.Lock()
	if len(m.hostPending)+len(m.hostFlushing) > 0 {
		hostSet := make(map[string]struct{}, len(m.hostPending)+len(m.hostFlushing))
		for hid, buf := range m.hostPending {
			if len(buf) > 0 {
				hostSet[hid] = struct{}{}
			}
		}
		for hid, cnt := range m.hostFlushing {
			if cnt > 0 {
				hostSet[hid] = struct{}{}
			}
		}
		for hid := range hostSet {
			tasks = append(tasks, flushTask{hostID: hid})
		}
	}
	m.hostBufMu.Unlock()

	m.netBufMu.Lock()
	if len(m.netPending)+len(m.netFlushing)+len(m.netRollupPending)+len(m.netRollupFlushing) > 0 {
		netSet := make(map[string]struct{}, len(m.netPending)+len(m.netFlushing)+len(m.netRollupPending)+len(m.netRollupFlushing))
		for hid, buf := range m.netPending {
			if len(buf) > 0 {
				netSet[hid] = struct{}{}
			}
		}
		for hid, cnt := range m.netFlushing {
			if cnt > 0 {
				netSet[hid] = struct{}{}
			}
		}
		globalOver := m.netRollupTotalEntries >= netRollupGlobalMaxEntries
		for hid, rb := range m.netRollupPending {
			if rb.entryCount() == 0 {
				continue
			}
			if forceRollup || globalOver || rb.hasDueBuckets(nowMs, nowWall) {
				netSet[hid] = struct{}{}
			}
		}
		if forceRollup {
			for hid, rb := range m.netRollupFlushing {
				if rb.entryCount() > 0 {
					netSet[hid] = struct{}{}
				}
			}
		}
		for hid := range netSet {
			tasks = append(tasks, flushTask{isNet: true, hostID: hid})
		}
	}
	m.netBufMu.Unlock()

	if len(tasks) == 0 {
		return nil
	}
	runOne := func(t flushTask) error {
		if t.isNet {
			return m.flushNetMetrics(t.hostID, forceRollup)
		}
		return m.FlushHostMetrics(t.hostID)
	}
	if len(tasks) == 1 {
		if err := runOne(tasks[0]); err != nil && !errors.Is(err, ErrShardPurging) {
			return err
		}
		return nil
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	if workers > len(tasks) {
		workers = len(tasks)
	}
	var nextIdx atomic.Int64
	var errMu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				i := int(nextIdx.Add(1) - 1)
				if i >= len(tasks) {
					return
				}
				if err := runOne(tasks[i]); err != nil && !errors.Is(err, ErrShardPurging) {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return firstErr
}

func (m *MetricsStore) finishHostFlushFail(hostID string, batch []model.HostMetricSample, requeue bool) {
	const maxRequeue = hostFlushMaxRows * 4
	m.hostBufMu.Lock()
	st := m.hostIngest[hostID]
	if requeue {
		st.FlushFailures++
	}
	lost := len(batch)
	if requeue && len(batch) > 0 {
		cur := m.hostPending[hostID]
		if len(batch)+len(cur) <= maxRequeue {
			merged := make([]model.HostMetricSample, 0, len(batch)+len(cur))
			merged = append(merged, batch...)
			merged = append(merged, cur...)
			m.hostPending[hostID] = merged
			lost = 0
		}
	}
	st.DroppedRows += uint64(lost)
	m.hostIngest[hostID] = st
	delete(m.hostFlushingBatch, hostID)
	if m.hostFlushing[hostID] <= 1 {
		delete(m.hostFlushing, hostID)
	} else {
		m.hostFlushing[hostID]--
	}
	m.hostBufMu.Unlock()
}

func (m *MetricsStore) flushHostMetricsLocked(hostID string) error {
	m.hostBufMu.Lock()
	rawPending := m.hostPending[hostID]
	if len(rawPending) == 0 {
		m.hostBufMu.Unlock()
		return nil
	}
	delete(m.hostPending, hostID)
	// 保存不可变在途批次快照供无 flush 读路径并发拷贝，后续排序在独立副本 work 上执行防数据竞争
	m.hostFlushingBatch[hostID] = rawPending
	m.hostFlushing[hostID]++
	m.hostBufMu.Unlock()

	committed := false
	requeueOnExit := true
	defer func() {
		if !committed {
			m.finishHostFlushFail(hostID, rawPending, requeueOnExit)
		}
	}()

	norm := append([]model.HostMetricSample(nil), rawPending...)
	sort.SliceStable(norm, func(i, j int) bool {
		return norm[i].TimestampMs < norm[j].TimestampMs
	})

	// 1. 按 UTC 日期分组单事务写入对应 raw 日分片
	byDay := make(map[string][]model.HostMetricSample, 2)
	var days []string
	for _, s := range norm {
		day := time.UnixMilli(s.TimestampMs).UTC().Format("20060102")
		if _, exists := byDay[day]; !exists {
			days = append(days, day)
		}
		byDay[day] = append(byDay[day], s)
	}
	sort.Strings(days)
	for _, day := range days {
		rel := filepath.Join("hosts", hostID, "raw_"+day+".db")
		if err := m.writeHostRawDay(hostID, rel, byDay[day]); err != nil {
			if errors.Is(err, ErrShardPurging) {
				requeueOnExit = false
			}
			return err
		}
	}

	// 2. 在内存中按桶合并 1m/1h Rollup 与 5 分钟精确账单桶增量，再单事务批量写入 rollup.db
	rollupRel := filepath.Join("hosts", hostID, "rollup.db")
	entry, err := m.acquireDB(rollupRel, hostRollupDDL, true)
	if err != nil {
		if errors.Is(err, ErrShardPurging) {
			requeueOnExit = false
		}
		return err
	}
	defer m.releaseDB(entry)

	m.hostBufMu.Lock()
	workPrev, hasWorkPrev := m.hostCommittedPrev[hostID]
	m.hostBufMu.Unlock()
	if !hasWorkPrev {
		workPrev, err = readBillingCursor(entry.db)
		if err != nil {
			return err
		}
	}

	agg1m := make(map[int64]*hostRollupAgg, 4)
	agg1h := make(map[int64]*hostRollupAgg, 2)
	aggBill := make(billingBuckets, 4)

	for _, s := range norm {
		m1 := (s.TimestampMs / 60000) * 60000
		a1, ok := agg1m[m1]
		if !ok {
			a1 = &hostRollupAgg{bucketMs: m1}
			agg1m[m1] = a1
		}
		a1.add(s)

		h1 := (s.TimestampMs / 3600000) * 3600000
		ah, ok := agg1h[h1]
		if !ok {
			ah = &hostRollupAgg{bucketMs: h1}
			agg1h[h1] = ah
		}
		ah.add(s)

		workPrev = aggBill.add(workPrev, s)
	}

	tx, err := entry.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := applyHostRollupAggs(tx, "host_rollup_1m", agg1m); err != nil {
		return err
	}
	if err := applyHostRollupAggs(tx, "host_rollup_1h", agg1h); err != nil {
		return err
	}
	if err := applyBillingBucketAggs(tx, aggBill); err != nil {
		return err
	}
	if err := saveBillingCursor(tx, workPrev); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	m.hostFlushTxCount.Add(1)

	// 严格遵循锁序 hostBufMu -> latestMu，原子清除在途快照、推进提交代次与已落盘计费游标
	m.hostBufMu.Lock()
	delete(m.hostFlushingBatch, hostID)
	if m.hostFlushing[hostID] <= 1 {
		delete(m.hostFlushing, hostID)
	} else {
		m.hostFlushing[hostID]--
	}
	st := m.hostIngest[hostID]
	st.CommittedRows += uint64(len(rawPending))
	st.LastCommitMs = m.nowUTC().UnixMilli()
	m.hostIngest[hostID] = st
	m.hostRollupCommitGen[hostID]++
	m.advanceBillingCacheLocked(hostID, aggBill, workPrev)
	m.hostCommittedPrev[hostID] = workPrev
	m.latestMu.Lock()
	for _, s := range norm {
		if cur, ok := m.latest[hostID]; !ok || s.TimestampMs >= cur.TimestampMs {
			m.latest[hostID] = s
		}
	}
	m.latestMu.Unlock()
	m.hostBufMu.Unlock()
	committed = true
	return nil
}

func (m *MetricsStore) writeHostRawDay(hostID, rel string, batch []model.HostMetricSample) error {
	entry, err := m.acquireDB(rel, hostRawDDL, false)
	if err != nil {
		return err
	}
	defer m.releaseDB(entry)

	tx, err := entry.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO host_raw(
		ts_ms, cpu_used, cpu_user, cpu_sys, cpu_iowait, cpu_irq, cpu_other, cpu_idle,
		load1, load5, load15, uptime_sec,
		mem_total, mem_used, mem_cache, mem_free, mem_avail, mem_used_pct, swap_total, swap_used,
		disk_total, disk_used, disk_avail, disk_read_bps, disk_write_bps, disk_io_util,
		net_rx_bps, net_tx_bps, net_rx_total, net_tx_total,
		tcp_estab, tcp_tw, tcp_retrans, tcp_in, tcp_out, tcp_drops, sockets_used, udp_inuse,
		health_score, health_cov, extra_json
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	m.latestMu.RLock()
	lastExtraTs, hasLastExtra := m.lastExtraWrite[hostID]
	m.latestMu.RUnlock()
	nextExtraTs := lastExtraTs
	wroteExtra := false

	for _, s := range batch {
		extra := ""
		if len(s.Partitions) > 0 || len(s.NICs) > 0 {
			// P1 瘦身：每 60 秒落盘一次 partitions/nics 明细，内存 latest 始终保持每 5 秒全量最新
			if !hasLastExtra || s.TimestampMs-nextExtraTs >= hostExtraWriteStepMs || s.TimestampMs < nextExtraTs {
				b, _ := json.Marshal(struct {
					Partitions []model.PartitionMetric `json:"partitions,omitempty"`
					NICs       []model.NICMetric       `json:"nics,omitempty"`
				}{s.Partitions, s.NICs})
				extra = string(b)
				if !hasLastExtra || s.TimestampMs > nextExtraTs {
					nextExtraTs = s.TimestampMs
					hasLastExtra = true
				}
				wroteExtra = true
			}
		}
		if _, err := stmt.Exec(
			s.TimestampMs, s.CPUUsedPct, s.CPUUserPct, s.CPUSysPct, s.CPUIOWaitPct, s.CPUIRQPct, s.CPUOtherPct, s.CPUIdlePct,
			s.Load1, s.Load5, s.Load15, s.UptimeSec,
			s.MemTotalBytes, s.MemUsedBytes, s.MemCacheBytes, s.MemFreeBytes, s.MemAvailBytes, s.MemUsedPct, s.SwapTotal, s.SwapUsed,
			s.DiskTotalBytes, s.DiskUsedBytes, s.DiskAvailBytes, s.DiskReadBps, s.DiskWriteBps, s.DiskIOUtilPct,
			s.NetRxBps, s.NetTxBps, s.NetRxBytesTotal, s.NetTxBytesTotal,
			s.TCPEstab, s.TCPTimeWait, s.TCPRetransRate, s.TCPInSegsRate, s.TCPOutSegsRate, s.TCPListenDrops, s.SocketsUsed, s.UDPInUse,
			s.HealthScore, s.HealthCoverage, extra,
		); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.hostFlushTxCount.Add(1)
	if wroteExtra {
		m.latestMu.Lock()
		if cur, ok := m.lastExtraWrite[hostID]; !ok || nextExtraTs > cur {
			m.lastExtraWrite[hostID] = nextExtraTs
		}
		m.latestMu.Unlock()
	}
	return nil
}

type billingBucketDelta struct {
	bucketMs  int64
	rxBytes   uint64
	txBytes   uint64
	coveredMs int64
}

func isSameBootSession(prev prevNetCounter, curr model.HostMetricSample) bool {
	if prev.BootID != "" && curr.BootID != "" {
		return prev.BootID == curr.BootID
	}
	if prev.UptimeSec > 0 && curr.UptimeSec > 0 {
		return curr.UptimeSec >= prev.UptimeSec
	}
	return !prev.resumed
}

// 按一分钟分割计数器差值，五分钟主桶和分钟明细共用这一次分配。
// 用累计值相减保留舍入的尾差，所有分钟合计严格等于计数器增量。
func distributeBillingInterval(prevMs, currMs int64, drx, dtx uint64) []billingBucketDelta {
	totalMs := currMs - prevMs
	if totalMs <= 0 {
		return nil
	}
	first := prevMs / billingMinuteMs * billingMinuteMs
	last := (currMs - 1) / billingMinuteMs * billingMinuteMs
	out := make([]billingBucketDelta, 0, (last-first)/billingMinuteMs+1)
	var allocRx, allocTx uint64
	for b := first; b <= last; b += billingMinuteMs {
		lo, hi := maxInt64(prevMs, b), min(currMs, b+billingMinuteMs)
		targetRx, targetTx := billingShare(drx, hi-prevMs, totalMs), billingShare(dtx, hi-prevMs, totalMs)
		out = append(out, billingBucketDelta{bucketMs: b, rxBytes: targetRx - allocRx, txBytes: targetTx - allocTx, coveredMs: hi - lo})
		allocRx, allocTx = targetRx, targetTx
	}
	return out
}

func (m *MetricsStore) snapshotHostMemRaw(hostID string) ([]model.HostMetricSample, []model.HostMetricSample, uint64, prevNetCounter, bool) {
	m.hostBufMu.Lock()
	gen := m.hostRollupCommitGen[hostID]
	prev, hasPrev := m.hostCommittedPrev[hostID]
	var fl, pd []model.HostMetricSample
	if src := m.hostFlushingBatch[hostID]; len(src) > 0 {
		fl = make([]model.HostMetricSample, len(src))
		copy(fl, src)
	}
	if src := m.hostPending[hostID]; len(src) > 0 {
		pd = make([]model.HostMetricSample, len(src))
		copy(pd, src)
	}
	m.hostBufMu.Unlock()
	return fl, pd, gen, prev, hasPrev
}

// GetLatestHostMetric 从内存热缓存读取节点最新快照（未命中则合并内存 flushing/pending 与最近 2 天最新分片 LIMIT 1，绝不触发强制刷盘）。
func (m *MetricsStore) GetLatestHostMetric(hostID string) (model.HostMetricSample, bool) {
	if !model.ValidID(hostID) {
		return model.HostMetricSample{}, false
	}
	m.latestMu.RLock()
	s, ok := m.latest[hostID]
	m.latestMu.RUnlock()
	if ok {
		return s, true
	}
	fl, pd, _, _, _ := m.snapshotHostMemRaw(hostID)
	var best model.HostMetricSample
	hasBest := false
	for _, item := range fl {
		if !hasBest || item.TimestampMs >= best.TimestampMs {
			best = item
			hasBest = true
		}
	}
	for _, item := range pd {
		if !hasBest || item.TimestampMs >= best.TimestampMs {
			best = item
			hasBest = true
		}
	}
	now := m.nowUTC()
	days := []string{now.Format("20060102"), now.AddDate(0, 0, -1).Format("20060102")}
	for _, day := range days {
		rel := filepath.Join("hosts", hostID, "raw_"+day+".db")
		if !m.hasShard(rel) {
			continue
		}
		if last, ok := m.queryHostRawLatest(rel, hostID); ok {
			if !hasBest || last.TimestampMs > best.TimestampMs {
				best = last
				hasBest = true
			}
			break
		}
	}
	if hasBest {
		m.latestMu.Lock()
		if cur, exists := m.latest[hostID]; !exists || best.TimestampMs > cur.TimestampMs {
			m.latest[hostID] = best
		} else {
			best = cur
		}
		m.latestMu.Unlock()
		return best, true
	}
	return model.HostMetricSample{}, false
}

func (m *MetricsStore) queryHostRawLatest(rel, _ string) (model.HostMetricSample, bool) {
	entry, err := m.acquireDB(rel, "", false)
	if err != nil {
		return model.HostMetricSample{}, false
	}
	defer m.releaseDB(entry)

	row := entry.db.QueryRow(hostRawSelect + `, extra_json FROM host_raw ORDER BY ts_ms DESC LIMIT 1`)
	var s model.HostMetricSample
	var extra string
	if err := row.Scan(append(hostRawDest(&s), &extra)...); err != nil {
		return model.HostMetricSample{}, false
	}
	if extra == "" {
		// 冷启动兜底（B13）：extra_json 每 60s 低频落盘，限定向前回溯最近 30 分钟窗口，避免无明细节点扫穿整日分片
		minTs := s.TimestampMs - hostExtraColdLookbackMs
		_ = entry.db.QueryRow(`SELECT extra_json FROM host_raw WHERE ts_ms >= ? AND extra_json != '' ORDER BY ts_ms DESC LIMIT 1`, minTs).Scan(&extra)
	}
	if extra != "" {
		var ex struct {
			Partitions []model.PartitionMetric `json:"partitions"`
			NICs       []model.NICMetric       `json:"nics"`
		}
		if json.Unmarshal([]byte(extra), &ex) == nil {
			s.Partitions = ex.Partitions
			s.NICs = ex.NICs
		}
	}
	return s, true
}

func (m *MetricsStore) backfillHostRawExtras(hostID string, rawDays map[string]struct{}, skipTs map[int64]struct{}, sampled []model.HostMetricSample) {
	byDay := make(map[string]map[int64][]int, len(rawDays))
	for i := range sampled {
		ts := sampled[i].TimestampMs
		if _, skip := skipTs[ts]; skip {
			continue
		}
		day := time.UnixMilli(ts).UTC().Format("20060102")
		if _, ok := rawDays[day]; !ok {
			continue
		}
		tsMap := byDay[day]
		if tsMap == nil {
			tsMap = make(map[int64][]int, len(sampled))
			byDay[day] = tsMap
		}
		tsMap[ts] = append(tsMap[ts], i)
	}
	const chunkSize = 250
	for day, tsMap := range byDay {
		rel := filepath.Join("hosts", hostID, "raw_"+day+".db")
		entry, err := m.acquireDB(rel, "", false)
		if err != nil {
			continue
		}
		tsList := make([]int64, 0, len(tsMap))
		for ts := range tsMap {
			tsList = append(tsList, ts)
		}
		sort.Slice(tsList, func(i, j int) bool { return tsList[i] < tsList[j] })
		for start := 0; start < len(tsList); start += chunkSize {
			end := start + chunkSize
			if end > len(tsList) {
				end = len(tsList)
			}
			chunk := tsList[start:end]
			args := make([]any, len(chunk))
			for i, ts := range chunk {
				args[i] = ts
			}
			q := `SELECT ts_ms, extra_json FROM host_raw WHERE ts_ms IN (?` + strings.Repeat(",?", len(chunk)-1) + `) AND extra_json != ''`
			rows, qerr := entry.db.Query(q, args...)
			if qerr != nil {
				continue
			}
			for rows.Next() {
				var ts int64
				var extra string
				if rows.Scan(&ts, &extra) == nil && extra != "" {
					var ex struct {
						Partitions []model.PartitionMetric `json:"partitions"`
						NICs       []model.NICMetric       `json:"nics"`
					}
					if json.Unmarshal([]byte(extra), &ex) == nil {
						for _, idx := range tsMap[ts] {
							sampled[idx].Partitions = ex.Partitions
							sampled[idx].NICs = ex.NICs
						}
					}
				}
			}
			_ = rows.Close()
		}
		m.releaseDB(entry)
	}
}

func finalizeBillingDerivedFields(res *model.BillingSummary, billingMode string) {
	res.TotalBytes = res.RxBytes + res.TxBytes
	switch billingMode {
	case "tx_only":
		res.BilledBytes = res.TxBytes
	case "max_dir":
		res.BilledBytes = maxUint64(res.TxBytes, res.RxBytes)
	default:
		res.BilledBytes = res.TotalBytes
	}
	if res.QuotaBytes > 0 {
		res.QuotaUsedPct = math.Min(999, float64(res.BilledBytes)*100.0/float64(res.QuotaBytes))
	}
	if res.ExpectedBuckets > 0 {
		res.CoverageRatio = math.Min(1.0, float64(res.ObservedBuckets)/float64(res.ExpectedBuckets))
		res.CoveragePct = math.Round(res.CoverageRatio*10000) / 100
	}
}

// --- 精准磁盘治理与秒级物理删库 ---

// safeChildDir 严格保证目标路径为 baseDir/<group> 的直接子目录，杜绝空 ID 或路径穿越误删父目录（P0-2）。
func (m *MetricsStore) safeChildDir(group, id string) (string, error) {
	if !model.ValidID(id) {
		return "", fmt.Errorf("%w: %q", model.ErrInvalidID, id)
	}
	parent := filepath.Clean(filepath.Join(m.baseDir, group))
	target := filepath.Clean(filepath.Join(parent, id))
	if filepath.Dir(target) != parent || target == parent || filepath.Base(target) != id {
		return "", fmt.Errorf("%w: escaped target path for %q", model.ErrInvalidID, id)
	}
	return target, nil
}

// PurgeHostGroupMetrics 仅清理指定主机某一数据分组（"hosts" 或 "network"）的过期日分片（beforeMs > 0）或全量目录（beforeMs <= 0）。
func (m *MetricsStore) PurgeHostGroupMetrics(hostID, group string, beforeMs int64) (int64, int, error) {
	if err := model.SafeHostID(hostID); err != nil {
		return 0, 0, err
	}
	if group != "hosts" && group != "network" {
		return 0, 0, fmt.Errorf("invalid metrics group: %q", group)
	}
	dir, err := m.safeChildDir(group, hostID)
	if err != nil {
		return 0, 0, err
	}

	var reclaimed int64
	var removedFiles int
	defer func() {
		if removedFiles > 0 {
			m.invalidateDiskUsage()
		}
	}()

	if beforeMs <= 0 {
		if group == "hosts" {
			hwLock := m.hostWriteLock(hostID)
			hwLock.Lock()
			defer hwLock.Unlock()
			m.hostBufMu.Lock()
			delete(m.hostPending, hostID)
			delete(m.hostFlushingBatch, hostID)
			delete(m.hostCommittedPrev, hostID)
			delete(m.billingCache, hostID)
			m.hostRollupCommitGen[hostID]++
			m.hostBufMu.Unlock()
		} else if group == "network" {
			nwLock := m.netWriteLock(hostID)
			nwLock.Lock()
			defer nwLock.Unlock()
			m.netBufMu.Lock()
			delete(m.netPending, hostID)
			delete(m.netFlushingBatch, hostID)
			if rb := m.netRollupPending[hostID]; rb != nil {
				m.netRollupTotalEntries -= rb.entryCount()
				if m.netRollupTotalEntries < 0 {
					m.netRollupTotalEntries = 0
				}
				delete(m.netRollupPending, hostID)
			}
			delete(m.netRollupFlushing, hostID)
			m.netRollupCommitGen[hostID]++
			m.netBufMu.Unlock()
			m.netRollupRecoveredCache.Delete(hostID)
		}
		prefix := filepath.Join(group, hostID) + string(filepath.Separator)
		m.beginPurgePrefix(prefix)
		defer m.endPurgePrefix(prefix)

		sz, cnt := dirSizeAndCount(dir)
		if cnt > 0 {
			if err := os.RemoveAll(dir); err != nil {
				return reclaimed, removedFiles, err
			}
			reclaimed += sz
			removedFiles += cnt
		}
		if group == "hosts" {
			m.latestMu.Lock()
			delete(m.latest, hostID)
			delete(m.lastExtraWrite, hostID)
			m.latestMu.Unlock()
		} else if removedFiles > 0 {
			m.bumpHostNetWriteGen(hostID)
		}
		return reclaimed, removedFiles, nil
	}

	if group == "hosts" {
		if err := m.FlushHostMetrics(hostID); err != nil {
			return 0, 0, err
		}
	} else {
		// 持锁覆盖最终核对和物理删除，期间不得再写入同一日期的迟到样本。
		nwLock := m.netWriteLock(hostID)
		nwLock.Lock()
		defer nwLock.Unlock()
		if err := m.flushNetMetricsLocked(hostID, true); err != nil {
			return 0, 0, err
		}
	}
	cutoffDay := time.UnixMilli(beforeMs).UTC().Format("20060102")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0, nil
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "raw_") && strings.HasSuffix(name, ".db") {
			day := strings.TrimSuffix(strings.TrimPrefix(name, "raw_"), ".db")
			if day < cutoffDay {
				if group == "network" {
					if _, err := m.verifyNetDayLocked(context.Background(), hostID, day, true); err != nil {
						return reclaimed, removedFiles, fmt.Errorf("check network rollup before pruning %s: %w", day, err)
					}
				}
				// O-10 / G3：在单分片删除屏障内排空句柄并物理删除 DB/WAL/SHM，期间禁止 acquireDB 重开同一分片
				rel := filepath.Join(group, hostID, name)
				func() {
					m.beginPurgeKey(rel)
					defer m.endPurgeKey(rel)
					for _, suffix := range []string{"", "-wal", "-shm"} {
						p := filepath.Join(dir, name+suffix)
						if st, err := os.Stat(p); err == nil {
							if os.Remove(p) == nil {
								reclaimed += st.Size()
								removedFiles++
							}
						}
					}
				}()
			}
		}
	}
	if group == "network" && removedFiles > 0 {
		m.bumpHostNetWriteGen(hostID)
	}
	return reclaimed, removedFiles, nil
}

// PurgeHostMetrics 安全清理指定主机全部（beforeMs<=0）或截止日期之前的过期日分片文件。
// 当 beforeMs > 0 时仅删除过期日分片。网络分片删除前先核对并补齐两层聚合。
func (m *MetricsStore) PurgeHostMetrics(hostID string, beforeMs int64) (int64, int, error) {
	b1, c1, err := m.PurgeHostGroupMetrics(hostID, "hosts", beforeMs)
	if err != nil {
		return b1, c1, err
	}
	b2, c2, err := m.PurgeHostGroupMetrics(hostID, "network", beforeMs)
	return b1 + b2, c1 + c2, err
}

// EnforceRetention 按初始默认 rawKeepDays 执行自动清理（兼容旧调用与单测）。
func (m *MetricsStore) EnforceRetention() (int64, int) {
	return m.EnforceRetentionWithPolicy(model.StorageRetentionConfig{
		DefaultMetricsKeepDays: m.rawKeepDays,
		DefaultNetworkKeepDays: m.rawKeepDays,
	})
}

// EnforceRetentionWithPolicy 按冷热分层与逐节点覆写策略清理各节点的 hosts（节点监控）与 network（网络数据）过期分片及 rollup 记录：
// - 高频原始日分片（raw_YYYYMMDD.db）：按 min(keepDays, 14 天) 留存，超期物理删除释放大头磁盘空间；
// - 中频 Rollup（host_rollup_1m / net_rollup_5m）：按 min(keepDays, 90 天) 留存；
// - 长期 Rollup（host_rollup_1h / net_rollup_1h）：按节点配置的 keepDays（默认 180 天 / 365 天）完整留存。
func (m *MetricsStore) EnforceRetentionWithPolicy(policy model.StorageRetentionConfig) (int64, int) {
	_ = m.FlushAll()
	norm := policy.Normalized()
	now := m.nowUTC()
	todayUTC := now.Format("20060102")
	var totalBytes int64
	var totalFiles int

	// 1. 节点监控（hosts）：高频 5s raw 上限 14 天，1m Rollup 上限 90 天，1h Rollup 遵循节点配置天数
	if entries, err := os.ReadDir(filepath.Join(m.baseDir, "hosts")); err == nil {
		for _, e := range entries {
			if !e.IsDir() || !model.ValidID(e.Name()) {
				continue
			}
			hostID := e.Name()
			mDays, _, _, _ := norm.EffectiveForHostNormalized(hostID)
			rawDays := mDays
			if rawDays > model.MaxRawMetricsKeepDays {
				rawDays = model.MaxRawMetricsKeepDays
			}
			cutoff := now.AddDate(0, 0, -rawDays).UnixMilli()
			b, c, _ := m.PurgeHostGroupMetrics(hostID, "hosts", cutoff)
			totalBytes += b
			totalFiles += c

			// 清理该主机 rollup.db 过期汇总行（O-21）
			rel := filepath.Join("hosts", hostID, "rollup.db")
			if m.hasShard(rel) {
				m1Days := mDays
				if m1Days > model.MaxHostRollup1mKeepDays {
					m1Days = model.MaxHostRollup1mKeepDays
				}
				h1Days := mDays
				billDays := mDays
				if billDays < 35 {
					billDays = 35
				}
				if billDays > 90 {
					billDays = 90
				}
				if m.pruneRollupDB(
					rel,
					now.AddDate(0, 0, -m1Days).UnixMilli(),
					now.AddDate(0, 0, -h1Days).UnixMilli(),
					now.AddDate(0, 0, -billDays).UnixMilli(),
				) {
					m.hostBufMu.Lock()
					delete(m.billingCache, hostID)
					m.hostBufMu.Unlock()
				}
			}
			_, walBytes := m.checkpointHistoricalWALsInDir(context.Background(), filepath.Join("hosts", hostID), todayUTC)
			totalBytes += walBytes
		}
	}

	// 2. 网络探测（network）：高频原始 raw 上限 14 天，5m Rollup 上限 90 天，1h Rollup 遵循节点配置天数（默认 365 天）
	if entries, err := os.ReadDir(filepath.Join(m.baseDir, "network")); err == nil {
		for _, e := range entries {
			if !e.IsDir() || !model.ValidID(e.Name()) {
				continue
			}
			hostID := e.Name()
			_, nDays, _, _ := norm.EffectiveForHostNormalized(hostID)
			rawDays := nDays
			if rawDays > model.MaxRawNetworkKeepDays {
				rawDays = model.MaxRawNetworkKeepDays
			}
			cutoff := now.AddDate(0, 0, -rawDays).UnixMilli()
			b, c, err := m.PurgeHostGroupMetrics(hostID, "network", cutoff)
			totalBytes += b
			totalFiles += c
			if err != nil {
				log.Printf("[storage] retaining network shards for host %s: %v", hostID, err)
				continue
			}

			rel := filepath.Join("network", hostID, "rollup.db")
			if m.hasShard(rel) {
				m5Days := nDays
				if m5Days > model.MaxNetRollup5mKeepDays {
					m5Days = model.MaxNetRollup5mKeepDays
				}
				h1Days := nDays
				m.pruneNetRollupDB(
					rel,
					now.AddDate(0, 0, -m5Days).UnixMilli(),
					now.AddDate(0, 0, -h1Days).UnixMilli(),
				)
			}
			_, walBytes := m.checkpointHistoricalWALsInDir(context.Background(), filepath.Join("network", hostID), todayUTC)
			totalBytes += walBytes
		}
	}

	return totalBytes, totalFiles
}

func (m *MetricsStore) pruneRollupDB(rel string, m1Cutoff, h1Cutoff, billCutoff int64) bool {
	entry, err := m.acquireDB(rel, "", true)
	if err != nil {
		return false
	}
	defer m.releaseDB(entry)
	var deleted, billDeleted int64
	if res, err := entry.db.Exec(`DELETE FROM host_rollup_1m WHERE bucket_ms < ?`, m1Cutoff); err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
		}
	}
	if res, err := entry.db.Exec(`DELETE FROM host_rollup_1h WHERE bucket_ms < ?`, h1Cutoff); err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
		}
	}
	if res, err := entry.db.Exec(`DELETE FROM billing_5m WHERE bucket_ms < ?`, billCutoff); err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
			billDeleted += n
		}
	}
	if deleted > 0 {
		_, _ = entry.db.Exec(`PRAGMA incremental_vacuum(256)`)
		_, _ = entry.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	return billDeleted > 0
}

// InspectStorageUsage 保留同步落盘核算语义，供需要写入屏障的离线检查使用。
// 在线查询使用 DiskUsage。
func (m *MetricsStore) InspectStorageUsage(hostNames map[string]string) []model.StorageUsageEntry {
	if err := m.FlushAll(); err != nil {
		return nil
	}
	out, err := m.scanDiskUsage()
	if err != nil {
		return nil
	}
	for i := range out {
		out[i].HostName = hostNames[out[i].HostID]
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TotalBytes > out[j].TotalBytes })
	return out
}

// --- 辅助函数 ---

func dirSizeAndCount(dir string) (int64, int) {
	var total int64
	var cnt int
	_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			total += info.Size()
			cnt++
		}
		return nil
	})
	return total, cnt
}

func enumerateUTCDays(fromMs, toMs int64) []string {
	if toMs < fromMs {
		return nil
	}
	cur := time.UnixMilli(fromMs).UTC().Truncate(24 * time.Hour)
	end := time.UnixMilli(toMs).UTC().Truncate(24 * time.Hour)
	var out []string
	for !cur.After(end) {
		out = append(out, cur.Format("20060102"))
		cur = cur.Add(24 * time.Hour)
	}
	return out
}

// billingWindowUTC 使用当月 1 号锚点计算跨月账期，彻底杜绝 3 月 31 日等月末调用 AddDate(0, ±1, 0) 跳月问题。
func billingWindowUTC(cfg model.BillingConfig, now time.Time) (time.Time, time.Time) {
	now = now.UTC()
	switch cfg.Cycle {
	case "monthly":
		day, hh, mm := parseResetSchedule(cfg.ResetScheduleUTC, 1)
		firstOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		cand := clampMonthlyDate(now.Year(), now.Month(), day, hh, mm)
		if cand.After(now) {
			prevMonth := firstOfMonth.AddDate(0, -1, 0)
			start := clampMonthlyDate(prevMonth.Year(), prevMonth.Month(), day, hh, mm)
			return start, cand
		}
		nextMonth := firstOfMonth.AddDate(0, 1, 0)
		end := clampMonthlyDate(nextMonth.Year(), nextMonth.Month(), day, hh, mm)
		return cand, end
	case "weekly":
		wd, hh, mm := parseResetSchedule(cfg.ResetScheduleUTC, 1)
		curWD := int(now.Weekday())
		diff := (curWD + 7 - (wd % 7)) % 7
		base := time.Date(now.Year(), now.Month(), now.Day()-diff, hh, mm, 0, 0, time.UTC)
		if base.After(now) {
			base = base.AddDate(0, 0, -7)
		}
		return base, base.AddDate(0, 0, 7)
	default:
		return now.Add(-30 * 24 * time.Hour), now
	}
}

func parseResetSchedule(s string, defaultDay int) (day, hh, mm int) {
	day = defaultDay
	s = strings.TrimSpace(s)
	if s == "" || s == "none" {
		return day, 0, 0
	}
	parts := strings.Split(s, "-")
	if len(parts) >= 1 {
		if d, err := strconv.Atoi(parts[0]); err == nil && d >= 1 && d <= 31 {
			day = d
		}
	}
	if len(parts) >= 2 {
		hm := strings.Split(parts[1], ":")
		if len(hm) >= 2 {
			hh, _ = strconv.Atoi(hm[0])
			mm, _ = strconv.Atoi(hm[1])
		}
	}
	return day, hh, mm
}

func clampMonthlyDate(year int, month time.Month, day, hh, mm int) time.Time {
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, hh, mm, 0, 0, time.UTC)
}

func floatLessNaN(a, b float64) bool {
	return a < b || (math.IsNaN(a) && !math.IsNaN(b))
}

func quickselectFloat64(a []float64, k int) float64 {
	lo, hi := 0, len(a)-1
	depthLimit := 2 * bitsLenInt(len(a))
	for lo < hi {
		if hi-lo <= 16 {
			for i := lo + 1; i <= hi; i++ {
				v := a[i]
				j := i - 1
				for j >= lo && floatLessNaN(v, a[j]) {
					a[j+1] = a[j]
					j--
				}
				a[j+1] = v
			}
			return a[k]
		}
		if depthLimit <= 0 {
			sort.Float64s(a[lo : hi+1])
			return a[k]
		}
		depthLimit--
		mid := lo + (hi-lo)/2
		if floatLessNaN(a[mid], a[lo]) {
			a[lo], a[mid] = a[mid], a[lo]
		}
		if floatLessNaN(a[hi], a[lo]) {
			a[lo], a[hi] = a[hi], a[lo]
		}
		if floatLessNaN(a[mid], a[hi]) {
			a[mid], a[hi] = a[hi], a[mid]
		}
		pivot := a[hi]
		lt, i, gt := lo, lo, hi
		for i <= gt {
			if floatLessNaN(a[i], pivot) {
				a[lt], a[i] = a[i], a[lt]
				lt++
				i++
			} else if floatLessNaN(pivot, a[i]) {
				a[i], a[gt] = a[gt], a[i]
				gt--
			} else {
				i++
			}
		}
		if k < lt {
			hi = lt - 1
		} else if k > gt {
			lo = gt + 1
		} else {
			return pivot
		}
	}
	return a[k]
}

func bitsLenInt(n int) int {
	b := 0
	for n > 0 {
		n >>= 1
		b++
	}
	return b
}

// percentileFloat64 使用原地三路 Introselect（平均 O(N)、零额外分配；全仓调用方均允许原地重排输入切片）。
func percentileFloat64(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	idx := int(math.Ceil(float64(len(vals))*q)) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(vals) {
		idx = len(vals) - 1
	}
	return quickselectFloat64(vals, idx)
}

func maxUint64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
