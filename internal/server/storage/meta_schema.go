package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"hostmoon/pkg/model"
)

// SecretPlaceholder 是脱敏输出敏感字段（bot_token/hmac_secret/proxy_url）时使用的统一占位符。
const SecretPlaceholder = "***CONFIGURED***"

const maxAuthCacheEntries = 512

var (
	ErrNotFound             = errors.New("not found")
	ErrDuplicateRun         = errors.New("duplicate task run")
	ErrTokenAlreadyConsumed = errors.New("bootstrap token already consumed")
	ErrSSHHostKeyChanged    = errors.New("ssh host public key unexpectedly changed for active installation")
	ErrSSHGrantAlreadyUsed  = errors.New("ssh grant already consumed")
	ErrSSHGrantRevoked      = errors.New("ssh grant revoked")
	ErrSSHGrantExpired      = errors.New("ssh grant expired")
	ErrSSHGrantMismatch     = errors.New("ssh grant verification mismatch")
	ErrWebSessionInvalid    = errors.New("web session expired or logged out")
)

// CachedAccessPolicy 保存已反序列化的访问控制策略及预解析 CIDR 网段，避免热路径重复查库与 ParseCIDR。
type CachedAccessPolicy struct {
	Policy         model.AccessPolicy
	TrustedProxies []*net.IPNet
	LANAllow       []*net.IPNet
	AdminAllow     []*net.IPNet
	MCPAllow       []*net.IPNet
}

// ImmutableAccessPolicy 保存只读不可变的访问控制策略及预解析 netip.Prefix 列表，供并发热路径无锁原子读取。
type ImmutableAccessPolicy struct {
	Policy               model.AccessPolicy
	LANPrefixes          []netip.Prefix
	AdminAllowPrefixes   []netip.Prefix
	MCPAllowPrefixes     []netip.Prefix
	TrustedProxyPrefixes []netip.Prefix
}

type cachedAPIToken struct {
	tok       model.APIToken
	hasExpiry bool
	expiresAt time.Time
}

type hostsLoadCall struct {
	wg        sync.WaitGroup
	reqGen    int64
	reqHasGen bool
	list      []model.Host
	byID      map[string]int
	resGen    int64
	resHasGen bool
	err       error
}

type attemptStreamKey struct {
	attemptID int64
	stream    string
}

type attemptStreamState struct {
	maxBytes    int
	approxBytes int
	nextSeq     int64
	chunkCount  int
	truncated   bool
}

// MetaStore 管理 HostMoon 核心业务元数据（SQLite WAL + synchronous=NORMAL + 读写分离 + _txlock=immediate + 版本化迁移）。
type MetaStore struct {
	db                *sql.DB
	readDB            *sql.DB
	path              string
	vault             *Vault
	mu                sync.RWMutex
	nowFn             func() time.Time // 默认 time.Now，测试可注入假时钟验证宽限期与过期逻辑
	onSSHRevokeQueued func([]model.DirectSSHRevokeOutbox)
	taskPolicy        taskPolicySQL
	// hm:if network
	traceGen              atomic.Uint64 // 路由记录或 IP Geo 人工标定变更代次，供上层途经点缓存自动失效
	globalTraceGen        atomic.Uint64 // 全球双向历史独立变更代次，不影响四网途经点缓存
	traceHistoryRevision  atomic.Value  // string，仅用于四网历史旧页失效，不随采集递增
	globalHistoryRevision atomic.Value  // string，全球历史独立失效
	// hm:end

	// 热路径只读元数据内存缓存（写路径同步失效，返回拷贝防调用方篡改）
	cacheMu                 sync.RWMutex
	settingsCacheGen        uint64
	accessPolicy            atomic.Pointer[accessPolicySnapshot]
	directSSHSettingsLoaded bool
	directSSHSettingsRaw    string
	directSSHSettingsCached *model.DirectSSHSettings
	publicPortalLoaded      bool
	publicPortalRaw         string
	publicPortalCached      *model.PublicPortalConfig
	// hm:if network
	netProbeSettingsLoaded bool
	netProbeSettingsCached model.NetworkProbeSettings
	// hm:end
	alertRulesLoaded bool
	alertRulesCached []model.AlertRule
	hostsLoaded      bool
	hostsCacheGen    int64
	hostsCached      []model.Host
	hostsByID        map[string]int
	hostsSFMu        sync.Mutex
	hostsSFCall      *hostsLoadCall

	// 配置表写失效内存快照缓存（带 generation 守卫，返回拷贝防调用方污染）
	netProbeTargetsGen    uint64
	netProbeTargetsLoaded bool
	netProbeTargetsCached []model.NetProbeTarget
	netProbeTargetsByID   map[string]int

	// B3：step_attempt_chunks 分片写入序号与大小估算状态（配合分片锁消除同 attempt 并发写竞态）
	attemptLocks   [16]sync.Mutex
	attemptChunkMu sync.Mutex
	attemptChunks  map[attemptStreamKey]*attemptStreamState

	// API Token 有界写穿失效内存缓存
	apiTokCacheMu  sync.RWMutex
	apiTokCacheGen uint64
	apiTokCache    map[string]cachedAPIToken

	// 主机心跳内存缓冲（60s 批量单事务 flush，读路径实时合并最新心跳时间）
	hbMu              sync.Mutex
	pendingHeartbeats map[string]time.Time
	latestHeartbeats  map[string]time.Time

	// API Token last_used_at 60s 节流异步批写（懒启动 goroutine，Close 时优雅排空退出）
	tokUseMu        sync.Mutex
	tokLastEnqueued map[string]time.Time
	tokPending      map[string]time.Time
	tokLatest       map[string]time.Time
	tokWakeCh       chan struct{}
	tokStopCh       chan struct{}
	tokDoneCh       chan struct{}
	tokBgOnce       sync.Once
	tokBgStarted    atomic.Bool
	closed          atomic.Bool
	closeOnce       sync.Once
}

// ro 返回只读查询连接池；测试直接构造或内存库场景自动回退到主连接 s.db。
func (s *MetaStore) ro() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// SetOnSSHRevokeQueued 注册直连 SSH 撤销 Outbox 落盘后的即时推送回调（在 SQL 事务提交后触发）。
func (s *MetaStore) SetOnSSHRevokeQueued(fn func([]model.DirectSSHRevokeOutbox)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onSSHRevokeQueued = fn
}

func (s *MetaStore) emitSSHRevokeQueued(items []model.DirectSSHRevokeOutbox) {
	if len(items) == 0 {
		return
	}
	s.mu.RLock()
	fn := s.onSSHRevokeQueued
	s.mu.RUnlock()
	if fn != nil {
		fn(items)
	}
}

// OpenMetaStore 打开并迁移元数据库。
func OpenMetaStore(dataDir string) (*MetaStore, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	vault, err := OpenOrInitVault(dataDir)
	if err != nil {
		return nil, fmt.Errorf("init vault: %w", err)
	}
	dbPath := filepath.Join(dataDir, "hostmoon.db")
	isMemory := strings.Contains(dataDir, ":memory:") || strings.Contains(dataDir, "mode=memory")
	isFreshDB := false
	if !isMemory {
		if st, serr := os.Stat(dbPath); os.IsNotExist(serr) || (serr == nil && st.Size() == 0) {
			isFreshDB = true
		}
	}
	// P0-10：加 _txlock=immediate 让写事务一开始就获取 RESERVED 锁，消除并发读转写触发的 SQLITE_BUSY 死锁；
	// 写连接池固定 1 连接消除同进程写争用，读连接池独立 8 连接（query_only=ON）实现 WAL 并发无阻塞读取。
	// B12：仅全新空库在初始化 page 1 前开启 auto_vacuum=INCREMENTAL，存量库绝不在启动热路径执行阻塞 VACUUM。
	autoVacuumPrefix := ""
	if isFreshDB {
		autoVacuumPrefix = "_pragma=auto_vacuum(INCREMENTAL)&"
	}
	writeDSN := fmt.Sprintf(
		"file:%s?%s_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=cache_size(-16384)&_pragma=mmap_size(67108864)&_pragma=temp_store(MEMORY)&_pragma=wal_autocheckpoint(2000)&_pragma=journal_size_limit(67108864)&_txlock=immediate",
		dbPath, autoVacuumPrefix,
	)
	db, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &MetaStore{
		db:                db,
		path:              dbPath,
		vault:             vault,
		nowFn:             time.Now,
		attemptChunks:     make(map[attemptStreamKey]*attemptStreamState),
		pendingHeartbeats: make(map[string]time.Time),
		latestHeartbeats:  make(map[string]time.Time),
		apiTokCache:       make(map[string]cachedAPIToken),
		tokLastEnqueued:   make(map[string]time.Time),
		tokPending:        make(map[string]time.Time),
		tokLatest:         make(map[string]time.Time),
		tokWakeCh:         make(chan struct{}, 1),
		tokStopCh:         make(chan struct{}),
		tokDoneCh:         make(chan struct{}),
	}
	// hm:if network
	s.traceHistoryRevision.Store(rand.Text())
	s.globalHistoryRevision.Store(rand.Text())
	// hm:end
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate meta db: %w", err)
	}
	if err := s.ensureDefaults(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ensure default settings: %w", err)
	}
	if isMemory {
		s.readDB = db
	} else {
		readDSN := fmt.Sprintf(
			"file:%s?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=cache_size(-16384)&_pragma=mmap_size(67108864)&_pragma=temp_store(MEMORY)&_pragma=query_only(ON)",
			dbPath,
		)
		rdb, err := sql.Open("sqlite", readDSN)
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open meta read db: %w", err)
		}
		rdb.SetMaxOpenConns(8)
		rdb.SetMaxIdleConns(8)
		s.readDB = rdb
	}
	return s, nil
}

func (s *MetaStore) nowUTC() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *MetaStore) nowRFC3339() string {
	return s.nowUTC().Format(time.RFC3339Nano)
}

func (s *MetaStore) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		if s.tokBgStarted.Load() && s.tokStopCh != nil {
			close(s.tokStopCh)
			<-s.tokDoneCh
		}
		_ = s.FlushAPITokenLastUsed()
		_ = s.FlushHostHeartbeats()
		if s.readDB != nil && s.readDB != s.db {
			if err := s.readDB.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		if s.db != nil {
			if err := s.db.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
	})
	return closeErr
}

// BackupTo 使用 SQLite 原生 VACUUM INTO 生成事务一致性单文件备份快照（热备份无损）。
// 磁盘库场景使用独立短命连接执行，避免占用并阻塞 s.db 唯一写连接槽；内存库回退 s.db。
func (s *MetaStore) BackupTo(ctx context.Context, dstPath string) error {
	_ = os.Remove(dstPath)
	if s.path == "" || strings.Contains(s.path, ":memory:") || strings.Contains(s.path, "mode=memory") {
		_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, dstPath)
		return err
	}
	backupDSN := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)", s.path)
	bdb, err := sql.Open("sqlite", backupDSN)
	if err != nil {
		return err
	}
	defer func() { _ = bdb.Close() }()
	bdb.SetMaxOpenConns(1)
	bdb.SetMaxIdleConns(1)
	_, err = bdb.ExecContext(ctx, `VACUUM INTO ?`, dstPath)
	return err
}

func (s *MetaStore) migrate() error {
	isMemory := s.path == "" || strings.Contains(s.path, ":memory:") || strings.Contains(s.path, "mode=memory")
	if !isMemory {
		var objCnt int
		if err := s.db.QueryRow(`SELECT COUNT(1) FROM sqlite_master`).Scan(&objCnt); err == nil && objCnt == 0 {
			_, _ = s.db.Exec(`PRAGMA auto_vacuum = INCREMENTAL;`)
		}
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS folders (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			name TEXT NOT NULL,
			sort_order INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			UNIQUE(kind, name)
		);`,
		`CREATE TABLE IF NOT EXISTS hosts (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			kind TEXT NOT NULL,
			profile TEXT NOT NULL,
			folder_id TEXT DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			active_install_id TEXT DEFAULT '',
			desired_config_v INTEGER NOT NULL DEFAULT 1,
			applied_config_v INTEGER NOT NULL DEFAULT 0,
			applied_digest TEXT NOT NULL DEFAULT '',
			inbound_error TEXT NOT NULL DEFAULT '',
			clock_offset_ms INTEGER NOT NULL DEFAULT 0,
			actual_listen TEXT NOT NULL DEFAULT '',
			ssh_host_pub_key TEXT NOT NULL DEFAULT '',
			ssh_host_pub_key_inst TEXT NOT NULL DEFAULT '',
			ssh_host_key_fp TEXT NOT NULL DEFAULT '',
			ssh_listening TEXT NOT NULL DEFAULT '',
			ssh_actual_mode TEXT NOT NULL DEFAULT '',
			ssh_error TEXT NOT NULL DEFAULT '',
			policy_allow_inbound INTEGER,
			policy_allow_ops INTEGER,
			policy_source TEXT NOT NULL DEFAULT '',
			retired_gen INTEGER NOT NULL DEFAULT 0,
			last_heartbeat_at TEXT,
			data_json TEXT NOT NULL,
			caps_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		// P0-4b：不设 ON DELETE CASCADE，删除主机后软留存已吊销墓碑直至证书自然过期
		`CREATE TABLE IF NOT EXISTS agent_installations (
			id TEXT PRIMARY KEY,
			host_id TEXT NOT NULL,
			cert_serial TEXT NOT NULL UNIQUE,
			prev_cert_serial TEXT NOT NULL DEFAULT '',
			prev_grace_until TEXT,
			pubkey_sha256 TEXT NOT NULL,
			status TEXT NOT NULL,
			issued_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			revoked_at TEXT,
			agent_version TEXT DEFAULT '',
			last_remote_ip TEXT DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_install_host ON agent_installations(host_id, status);`,
		`CREATE TABLE IF NOT EXISTS bootstrap_tokens (
			token_hash TEXT PRIMARY KEY,
			id TEXT NOT NULL UNIQUE,
			host_id TEXT NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
			profile TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			consumed_at TEXT,
			bound_pubkey TEXT DEFAULT '',
			issued_cert TEXT DEFAULT '',
			issued_inst_id TEXT DEFAULT ''
		);`,
		`CREATE TABLE IF NOT EXISTS net_probe_targets (
			id TEXT PRIMARY KEY,
			source_host_id TEXT NOT NULL,
			target_host_id TEXT DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			data_json TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_netprobe_src ON net_probe_targets(source_host_id, enabled);`,
		`CREATE TABLE IF NOT EXISTS task_runs (
			id TEXT PRIMARY KEY,
			task_id TEXT DEFAULT '',
			task_revision INTEGER NOT NULL DEFAULT 0,
			name TEXT NOT NULL,
			source TEXT NOT NULL,
			actor TEXT NOT NULL,
			status TEXT NOT NULL,
			snapshot_json TEXT NOT NULL,
			idempotency_key TEXT DEFAULT '',
			scheduled_for TEXT,
			cancel_requested INTEGER NOT NULL DEFAULT 0,
			error TEXT DEFAULT '',
			created_at TEXT NOT NULL,
			started_at TEXT,
			ended_at TEXT
		);`,
		`CREATE TABLE IF NOT EXISTS step_attempts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id TEXT NOT NULL REFERENCES task_runs(id) ON DELETE CASCADE,
			step_index INTEGER NOT NULL,
			step_name TEXT NOT NULL,
			host_id TEXT NOT NULL,
			host_name TEXT NOT NULL,
			attempt INTEGER NOT NULL,
			status TEXT NOT NULL,
			exit_code INTEGER,
			timed_out INTEGER NOT NULL DEFAULT 0,
			stdout TEXT NOT NULL DEFAULT '',
			stderr TEXT NOT NULL DEFAULT '',
			truncated INTEGER NOT NULL DEFAULT 0,
			transfer_receipt TEXT NOT NULL DEFAULT '',
			progress_json TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL,
			ended_at TEXT
		);`,
		`CREATE INDEX IF NOT EXISTS idx_attempts_run ON step_attempts(run_id, step_index, attempt);`,
		// B3：step_attempts 输出 append-only 分片表，消除流式追加时的 O(N²) 整列重写放大
		`CREATE TABLE IF NOT EXISTS step_attempt_chunks (
			attempt_id INTEGER NOT NULL REFERENCES step_attempts(id) ON DELETE CASCADE,
			stream TEXT NOT NULL,
			seq INTEGER NOT NULL,
			data TEXT NOT NULL,
			PRIMARY KEY (attempt_id, stream, seq)
		) WITHOUT ROWID;`,
		`CREATE TABLE IF NOT EXISTS alert_rules (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			kind TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			data_json TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS alert_incidents (
			id TEXT PRIMARY KEY,
			rule_id TEXT NOT NULL,
			rule_name TEXT NOT NULL,
			rule_kind TEXT NOT NULL,
			host_id TEXT DEFAULT '',
			host_name TEXT DEFAULT '',
			target_ref TEXT DEFAULT '',
			severity TEXT NOT NULL,
			state TEXT NOT NULL,
			version INTEGER NOT NULL DEFAULT 1,
			value REAL NOT NULL DEFAULT 0,
			summary TEXT NOT NULL,
			context_json TEXT NOT NULL DEFAULT '{}',
			causation_id TEXT DEFAULT '',
			ack_by TEXT DEFAULT '',
			ack_at TEXT,
			started_at TEXT NOT NULL,
			last_eval_at TEXT NOT NULL,
			resolved_at TEXT
		);`,
		`CREATE INDEX IF NOT EXISTS idx_incidents_state ON alert_incidents(state, started_at DESC);`,
		`CREATE TABLE IF NOT EXISTS alert_channels (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			kind TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			config_json TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS outbox_events (
			id TEXT PRIMARY KEY,
			topic TEXT NOT NULL,
			channel_id TEXT DEFAULT '',
			payload_json TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			next_try_at TEXT NOT NULL,
			last_error TEXT DEFAULT '',
			created_at TEXT NOT NULL,
			due_ms INTEGER,
			priority INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS api_tokens (
			id TEXT PRIMARY KEY,
			token_hash TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL,
			prefix TEXT NOT NULL,
			scope TEXT NOT NULL,
			data_json TEXT NOT NULL,
			expires_at TEXT,
			last_used_at TEXT,
			revoked INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS audit_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			at TEXT NOT NULL,
			actor TEXT NOT NULL,
			source_ip TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			resource TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			result TEXT NOT NULL DEFAULT 'ok'
		);`,
		`CREATE INDEX IF NOT EXISTS idx_audit_at ON audit_logs(at DESC);`,
		`CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS web_sessions (
			session_hash TEXT PRIMARY KEY,
			username TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		);`,
		// v5：一键直连免密 SSH（一次性 Grant、活跃直连会话、持久化撤销 Outbox）
		`CREATE TABLE IF NOT EXISTS direct_ssh_grants (
			id TEXT PRIMARY KEY,
			token_sha256 TEXT NOT NULL UNIQUE,
			host_id TEXT NOT NULL,
			host_name TEXT NOT NULL DEFAULT '',
			installation_id TEXT NOT NULL,
			session_hash TEXT NOT NULL,
			session_ref TEXT NOT NULL,
			actor TEXT NOT NULL,
			target_user TEXT NOT NULL,
			mode TEXT NOT NULL,
			max_lease_sec INTEGER NOT NULL DEFAULT 60,
			status TEXT NOT NULL DEFAULT 'prepared',
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			consumed_at TEXT,
			consumed_remote_ip TEXT NOT NULL DEFAULT '',
			connection_id TEXT NOT NULL DEFAULT '',
			revoked_at TEXT,
			revoke_reason TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_ssh_grants_session ON direct_ssh_grants(session_hash, status);`,
		`CREATE INDEX IF NOT EXISTS idx_ssh_grants_host ON direct_ssh_grants(host_id, created_at DESC);`,
		`CREATE TABLE IF NOT EXISTS direct_ssh_connections (
			id TEXT PRIMARY KEY,
			grant_id TEXT NOT NULL UNIQUE,
			host_id TEXT NOT NULL,
			host_name TEXT NOT NULL DEFAULT '',
			installation_id TEXT NOT NULL,
			session_hash TEXT NOT NULL,
			session_ref TEXT NOT NULL,
			actor TEXT NOT NULL,
			target_user TEXT NOT NULL,
			remote_ip TEXT NOT NULL DEFAULT '',
			client_version TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			started_at TEXT NOT NULL,
			last_renewed_at TEXT NOT NULL,
			lease_until TEXT NOT NULL,
			session_expires_at TEXT NOT NULL,
			closed_at TEXT,
			close_reason TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_ssh_conns_status ON direct_ssh_connections(status, host_id);`,
		`CREATE INDEX IF NOT EXISTS idx_ssh_conns_session ON direct_ssh_connections(session_hash, status);`,
		`CREATE TABLE IF NOT EXISTS direct_ssh_revokes (
			id TEXT PRIMARY KEY,
			host_id TEXT NOT NULL DEFAULT '',
			installation_id TEXT NOT NULL DEFAULT '',
			scope TEXT NOT NULL,
			connection_id TEXT NOT NULL DEFAULT '',
			session_ref TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			delivered_at TEXT,
			expires_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_ssh_revokes_pending ON direct_ssh_revokes(status, host_id, expires_at);`,
	}
	for _, st := range stmts {
		if _, err := s.db.Exec(st); err != nil {
			return fmt.Errorf("exec ddl: %w", err)
		}
	}

	// 兼容旧版数据库结构升级（v2）：
	// 1. 去除老表 agent_installations 的 ON DELETE CASCADE，并补齐轮换宽限期列
	if err := s.migrateAgentInstallationsDropCascade(); err != nil {
		return err
	}
	// 2. 幂等补齐新增列
	colUpgrades := []struct {
		table string
		col   string
		def   string
	}{
		{"alert_incidents", "retirement_pending", "INTEGER NOT NULL DEFAULT 0"},
		{"outbox_events", "due_ms", "INTEGER"},
		{"outbox_events", "priority", "INTEGER NOT NULL DEFAULT 0"},
		{"hosts", "applied_digest", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "inbound_error", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "clock_offset_ms", "INTEGER NOT NULL DEFAULT 0"},
		{"hosts", "actual_listen", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "ssh_host_pub_key", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "ssh_host_pub_key_inst", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "ssh_host_key_fp", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "ssh_listening", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "ssh_actual_mode", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "ssh_error", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "policy_allow_inbound", "INTEGER"},
		{"hosts", "policy_allow_ops", "INTEGER"},
		{"hosts", "policy_source", "TEXT NOT NULL DEFAULT ''"},
		{"agent_installations", "prev_cert_serial", "TEXT NOT NULL DEFAULT ''"},
		{"agent_installations", "prev_grace_until", "TEXT"},
		{"step_attempts", "progress_json", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, u := range colUpgrades {
		if err := s.ensureColumn(u.table, u.col, u.def); err != nil {
			return err
		}
	}
	if err := s.migrateAlertDelivery(); err != nil {
		return err
	}
	// hm:if network
	if err := s.migrateNetworkTraces(); err != nil {
		return err
	}
	// hm:end
	if err := s.initTaskPolicy(); err != nil {
		return err
	}
	// 幂等键同时保护即时命令与文件传输。
	_, _ = s.db.Exec(`DROP INDEX IF EXISTS idx_runs_idem;`)
	if _, err := s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS uidx_runs_idem ON task_runs(idempotency_key) WHERE idempotency_key != '';`); err != nil {
		return fmt.Errorf("create uidx_runs_idem: %w", err)
	}
	// 3.1 补齐热路径复合索引，消除 task_runs/step_attempts 全表扫描与 overflow page 遍历
	perfIndexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_runs_status_created ON task_runs(status, created_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_runs_created ON task_runs(created_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_runs_started ON task_runs(started_at DESC,id) WHERE started_at IS NOT NULL;`,
		`CREATE INDEX IF NOT EXISTS idx_runs_ended ON task_runs(ended_at DESC,id) WHERE ended_at IS NOT NULL;`,
		`CREATE INDEX IF NOT EXISTS idx_incidents_host_resolved ON alert_incidents(host_id,resolved_at DESC) WHERE state='resolved';`,
		`CREATE INDEX IF NOT EXISTS idx_incidents_counts ON alert_incidents(state,host_id,ack_by);`,
		`CREATE INDEX IF NOT EXISTS idx_incidents_page ON alert_incidents(started_at DESC,id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_incidents_host_page ON alert_incidents(host_id,started_at DESC,id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_attempts_run_host ON step_attempts(run_id, host_id);`,
		`CREATE INDEX IF NOT EXISTS idx_attempts_host_run ON step_attempts(host_id, run_id);`,
		// B12：补齐 PurgeOldHistory 分批清理所需索引
		`CREATE INDEX IF NOT EXISTS idx_incidents_state_resolved ON alert_incidents(state, resolved_at);`,
		`CREATE INDEX IF NOT EXISTS idx_delivery_order ON outbox_events(channel_id,
			CASE WHEN json_valid(payload_json) THEN json_extract(payload_json,'$.incident.id') END)
			WHERE status IN ('pending','sending');`,
		`CREATE INDEX IF NOT EXISTS idx_delivery_lease ON outbox_events(channel_id,due_ms) WHERE status='sending';`,
		`CREATE INDEX IF NOT EXISTS idx_outbox_status_created ON outbox_events(status, created_at);`,
		`CREATE INDEX IF NOT EXISTS idx_web_sessions_exp ON web_sessions(expires_at);`,
		`CREATE INDEX IF NOT EXISTS idx_bootstrap_exp ON bootstrap_tokens(expires_at);`,
		`CREATE INDEX IF NOT EXISTS idx_install_status_exp ON agent_installations(status, expires_at);`,
		`CREATE INDEX IF NOT EXISTS idx_ssh_grants_status_created ON direct_ssh_grants(status, created_at);`,
		`CREATE INDEX IF NOT EXISTS idx_ssh_conns_status_started ON direct_ssh_connections(status, started_at);`,
		`CREATE INDEX IF NOT EXISTS idx_ssh_revokes_exp ON direct_ssh_revokes(expires_at);`,
		// 轻量单行版本表 + hosts 触发器，保证跨子模块直接 UPDATE hosts 时内存缓存 100% 强一致失效
		`CREATE TABLE IF NOT EXISTS cache_versions (key TEXT PRIMARY KEY, gen INTEGER NOT NULL DEFAULT 0);`,
		`INSERT OR IGNORE INTO cache_versions(key, gen) VALUES ('hosts', 1);`,
		`CREATE TRIGGER IF NOT EXISTS trg_hosts_cache_ins AFTER INSERT ON hosts BEGIN UPDATE cache_versions SET gen = gen + 1 WHERE key = 'hosts'; END;`,
		`CREATE TRIGGER IF NOT EXISTS trg_hosts_cache_del AFTER DELETE ON hosts BEGIN UPDATE cache_versions SET gen = gen + 1 WHERE key = 'hosts'; END;`,
	}
	for _, idxSQL := range perfIndexes {
		if _, err := s.db.Exec(idxSQL); err != nil {
			return fmt.Errorf("create perf index/trigger: %w", err)
		}
	}

	// 7. 一次性迁移（version 9）：分小批裁剪历史 adhoc 巨型 task_runs.snapshot_json（>16KB），
	// 不在启动热路径执行全库阻塞 VACUUM（后续可在低峰维护窗口执行 VACUUM / auto_vacuum=INCREMENTAL 回收空页）。
	var v9Applied int
	_ = s.db.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE version = 9`).Scan(&v9Applied)
	if v9Applied == 0 {
		if err := s.migrateTrimLargeAdhocRunSnapshots(); err != nil {
			return fmt.Errorf("migrate trim adhoc snapshots: %w", err)
		}
	}

	// 8. 一次性迁移（version 10）：清理已被联合索引完全覆盖的 3 个冗余索引。
	var v10Applied int
	_ = s.db.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE version = 10`).Scan(&v10Applied)
	if v10Applied == 0 {
		for _, dropIdx := range []string{
			`DROP INDEX IF EXISTS idx_outbox_due`,
		} {
			if _, err := s.db.Exec(dropIdx); err != nil {
				return fmt.Errorf("drop redundant index: %w", err)
			}
		}
	}

	// 9. 一次性迁移（version 11）：彻底移除主机厂商 vendor 字段（清理 hosts.data_json 中的 $.vendor，若存在遗留 vendor 列则同步 DROP COLUMN）。
	var v11Applied int
	_ = s.db.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE version = 11`).Scan(&v11Applied)
	if v11Applied == 0 {
		if _, err := s.db.Exec(`UPDATE hosts SET data_json = json_remove(data_json, '$.vendor') WHERE json_type(data_json, '$.vendor') IS NOT NULL`); err != nil {
			return fmt.Errorf("migrate remove hosts data_json vendor: %w", err)
		}
		var hasVendorCol int
		if err := s.db.QueryRow(`SELECT COUNT(1) FROM pragma_table_info('hosts') WHERE lower(name) = 'vendor'`).Scan(&hasVendorCol); err == nil && hasVendorCol > 0 {
			if _, err := s.db.Exec(`ALTER TABLE hosts DROP COLUMN vendor`); err != nil {
				return fmt.Errorf("migrate drop hosts.vendor column: %w", err)
			}
		}
	}

	// v12 只清理旧版预置的游客页副标题，保留站点自定义内容和未知配置字段。
	now := s.nowRFC3339()
	if _, err := s.db.Exec(`UPDATE settings SET value_json = json_set(value_json,
			'$.subtitle', '', '$.updated_at', ?,
			'$.projection_version', COALESCE(json_extract(value_json, '$.projection_version'), 0) + 1),
			updated_at = ?
		WHERE key = 'public_portal' AND NOT EXISTS (SELECT 1 FROM schema_migrations WHERE version = 12)
			AND json_valid(value_json) AND json_extract(value_json, '$.subtitle') = ?`,
		now, now, "Global Nodes · Real-Time TLS Network · Service Health"); err != nil {
		return fmt.Errorf("migrate default public portal subtitle: %w", err)
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (12, ?)`, now); err != nil {
		return fmt.Errorf("record public portal subtitle migration: %w", err)
	}

	// B13：动态重建 trg_hosts_cache_upd，排除纯心跳列 last_heartbeat_at，覆盖 hosts 其余全部业务列（含 status）
	if err := s.rebuildHostsCacheUpdateTrigger(); err != nil {
		return fmt.Errorf("rebuild trg_hosts_cache_upd: %w", err)
	}

	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (1, ?)`, s.nowRFC3339())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (2, ?)`, s.nowRFC3339())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (3, ?)`, s.nowRFC3339())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (4, ?)`, s.nowRFC3339())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (5, ?)`, s.nowRFC3339())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (6, ?)`, s.nowRFC3339())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (9, ?)`, s.nowRFC3339())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (10, ?)`, s.nowRFC3339())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (11, ?)`, s.nowRFC3339())
	return nil
}

// migrateTrimLargeAdhocRunSnapshots 按游标分批裁剪历史超大 adhoc 快照，单批 100 行避免长时间锁库。
func (s *MetaStore) migrateTrimLargeAdhocRunSnapshots() error {
	const batchSize = 100
	lastID := ""
	totalTrimmed := 0
	type item struct {
		id     string
		source string
		snap   string
	}
	for {
		rows, err := s.db.Query(
			`SELECT id, source, snapshot_json FROM task_runs
			 WHERE id > ? AND source = 'adhoc' AND length(snapshot_json) > ?
			 ORDER BY id ASC LIMIT ?`,
			lastID, maxAdhocRunSnapshotBytes, batchSize,
		)
		if err != nil {
			return err
		}
		batch := make([]item, 0, batchSize)
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.source, &it.snap); err != nil {
				_ = rows.Close()
				return err
			}
			batch = append(batch, it)
		}
		_ = rows.Close()
		if len(batch) == 0 {
			break
		}
		lastID = batch[len(batch)-1].id

		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		for _, it := range batch {
			trimmed := sanitizeRunSnapshotJSON(it.source, it.snap)
			if trimmed != it.snap {
				if _, err := tx.Exec(`UPDATE task_runs SET snapshot_json = ? WHERE id = ?`, trimmed, it.id); err != nil {
					_ = tx.Rollback()
					return err
				}
				totalTrimmed++
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if len(batch) < batchSize {
			break
		}
	}
	if totalTrimmed > 0 {
		_, _ = s.db.Exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	}
	return nil
}

func (s *MetaStore) migrateAgentInstallationsDropCascade() error {
	var ddl string
	err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='agent_installations'`).Scan(&ddl)
	if err != nil {
		return err
	}
	if !strings.Contains(strings.ToUpper(ddl), "ON DELETE CASCADE") {
		return nil
	}
	// 先确保老表不含缺失列问题，直接按既有列重建无 CASCADE 新表
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`CREATE TABLE agent_installations_v2 (
		id TEXT PRIMARY KEY,
		host_id TEXT NOT NULL,
		cert_serial TEXT NOT NULL UNIQUE,
		prev_cert_serial TEXT NOT NULL DEFAULT '',
		prev_grace_until TEXT,
		pubkey_sha256 TEXT NOT NULL,
		status TEXT NOT NULL,
		issued_at TEXT NOT NULL,
		expires_at TEXT NOT NULL,
		revoked_at TEXT,
		agent_version TEXT DEFAULT '',
		last_remote_ip TEXT DEFAULT ''
	);`); err != nil {
		return fmt.Errorf("create agent_installations_v2: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO agent_installations_v2(
		id, host_id, cert_serial, pubkey_sha256, status, issued_at, expires_at, revoked_at, agent_version, last_remote_ip
	) SELECT id, host_id, cert_serial, pubkey_sha256, status, issued_at, expires_at, revoked_at, agent_version, last_remote_ip
	FROM agent_installations;`); err != nil {
		return fmt.Errorf("copy agent_installations: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE agent_installations;`); err != nil {
		return fmt.Errorf("drop old agent_installations: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE agent_installations_v2 RENAME TO agent_installations;`); err != nil {
		return fmt.Errorf("rename agent_installations_v2: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_install_host ON agent_installations(host_id, status);`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *MetaStore) rebuildHostsCacheUpdateTrigger() error {
	rows, err := s.db.Query(`PRAGMA table_info(hosts)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols := make([]string, 0, 32)
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if strings.EqualFold(name, "last_heartbeat_at") {
			continue
		}
		escaped := strings.ReplaceAll(name, `"`, `""`)
		cols = append(cols, `"`+escaped+`"`)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(cols) == 0 {
		return nil
	}
	if _, err := s.db.Exec(`DROP TRIGGER IF EXISTS trg_hosts_cache_upd;`); err != nil {
		return err
	}
	ddl := fmt.Sprintf(
		`CREATE TRIGGER trg_hosts_cache_upd AFTER UPDATE OF %s ON hosts BEGIN UPDATE cache_versions SET gen = gen + 1 WHERE key = 'hosts'; END;`,
		strings.Join(cols, ", "),
	)
	_, err = s.db.Exec(ddl)
	return err
}

func (s *MetaStore) ensureColumn(table, col, colDef string) error {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if strings.EqualFold(name, col) {
			return nil
		}
	}
	if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, col, colDef)); err != nil {
		return fmt.Errorf("add column %s.%s: %w", table, col, err)
	}
	return nil
}

func (s *MetaStore) ensureDefaults() error {
	// 默认分组
	for i, name := range []string{"VPS", "Home-LAN", "Devices"} {
		_, _ = s.db.Exec(`INSERT OR IGNORE INTO folders(id, kind, name, sort_order, created_at) VALUES (?, 'hosts', ?, ?, ?)`,
			"fld_host_"+strings.ToLower(strings.ReplaceAll(name, "-", "_")), name, i, s.nowRFC3339())
	}
	// 默认访问控制策略（支持公网，预留显式内网与白名单选项，MCP 默认公网开放）
	if _, err := s.GetSettingRaw("access_policy"); errors.Is(err, ErrNotFound) {
		pol := model.AccessPolicy{
			AdminMode:      model.AccessPublic,
			TrustedProxies: []string{"127.0.0.1", "::1"},
			LANAllowCIDRs: []string{
				"127.0.0.0/8", "::1/128",
			},
			AdminAllowCIDRs:    []string{},
			MCPPublicEnabled:   true,
			MCPAllowlistMode:   model.MCPAllowlistIndependent,
			MCPRateLimitPerMin: 120,
			UpdatedAt:          s.nowUTC(),
		}
		if err := s.SetSetting("access_policy", pol); err != nil {
			return err
		}
	}
	// 默认游客只读展示面板配置（白名单制，默认按主机单独开启）
	if _, err := s.GetSettingRaw("public_portal"); errors.Is(err, ErrNotFound) {
		showNetAlerts := model.NetworkEnabled()
		pub := model.PublicPortalConfig{
			Enabled:             true,
			SiteTitle:           "HostMoon Status",
			DefaultTheme:        "dark",
			ShowNodesTab:        true,
			ShowNetworkTab:      model.NetworkEnabled(),
			ShowCompareInPublic: model.NetworkEnabled(),
			ShowMeshInPublic:    model.NetworkEnabled(),
			ShowNetworkAlerts:   &showNetAlerts,
			ProjectionVersion:   1,
			UpdatedAt:           s.nowUTC(),
		}
		if err := s.SetSetting("public_portal", pub); err != nil {
			return err
		}
	}
	// 默认直连 SSH 全局目标账户（默认 root，满足零预配开箱体验，同时可全局改非 root 满足 CIS 合规）
	if _, err := s.GetSettingRaw("direct_ssh_settings"); errors.Is(err, ErrNotFound) {
		launchNative := true
		cfg := model.DirectSSHSettings{
			DefaultSSHTargetUser: model.DefaultSSHTargetUser,
			LaunchNativeTerminal: &launchNative,
			UpdatedAt:            s.nowUTC(),
		}
		if err := s.SetSetting("direct_ssh_settings", cfg); err != nil {
			return err
		}
	}
	// 默认告警规则模板（节点离线 & 入站带宽异常）
	var ruleCnt int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM alert_rules`).Scan(&ruleCnt)
	if ruleCnt == 0 {
		now := s.nowUTC()
		_ = s.SaveAlertRule(&model.AlertRule{
			ID: "rule_host_offline", Name: "主机离线告警", Kind: model.AlertHostOffline,
			Severity: "critical", Threshold: 90, ForSeconds: 60, CooldownSec: 300,
			SummaryTpl: "主机已离线超过 90 秒，请检查连通性或状态。", Enabled: true, CreatedAt: now, UpdatedAt: now,
		})
		_ = s.SaveAlertRule(&model.AlertRule{
			ID: "rule_inbound_anomaly", Name: "入站带宽异常", Kind: model.AlertInboundAnomaly,
			Severity: "warning", Threshold: 300, SecondaryVal: 0.6, ForSeconds: 300, CooldownSec: 600,
			Condition:  &model.AlertConditionConfig{EvalWindowSec: 60},
			SummaryTpl: "近 1 分钟平均入站速率持续 5 分钟达到 300 Mbps 以上且出站低于入站的 60%，请核查大流量来源。", Enabled: true, CreatedAt: now, UpdatedAt: now,
		})
	}
	// hm:if network
	// 一次性幂等初始化默认「网络性能降级告警」规则（新库与老库首次升级均生效；用户禁用/修改/删除后重启绝不重建或覆盖）
	if err := s.ensureDefaultNetHealthAlertRule(); err != nil {
		return err
	}
	// hm:end
	return nil
}

// --- Helpers ---

func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func parseTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") || strings.Contains(msg, "constraint failed: unique")
}
