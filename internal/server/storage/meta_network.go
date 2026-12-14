package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

// TraceGen 返回当前路由与 IP 地理位置标定的单调递增代次。
func (s *MetaStore) TraceGen() uint64 {
	if s == nil {
		return 0
	}
	return s.traceGen.Load()
}

// ChinaISPTargets 返回本库当前保存的四网模板，未配置时返回空数组。
func (s *MetaStore) ChinaISPTargets() ([]geo.ChinaISPTarget, error) {
	cfg, err := s.GetNetworkProbeSettings()
	if err == nil && cfg.ChinaISPTargets == nil {
		return []geo.ChinaISPTarget{}, nil
	}
	return cfg.ChinaISPTargets, err
}

// GetNetworkProbeSettings 返回持久化策略副本，写路径失效缓存。
func (s *MetaStore) GetNetworkProbeSettings() (model.NetworkProbeSettings, error) {
	s.cacheMu.RLock()
	if s.netProbeSettingsLoaded {
		cfg := s.netProbeSettingsCached
		s.cacheMu.RUnlock()
		cfg.ChinaISPTargets = slices.Clone(cfg.ChinaISPTargets)
		return cfg, nil
	}
	gen := s.settingsCacheGen
	s.cacheMu.RUnlock()

	cfg := model.NetworkProbeSettings{
		AnomalyPremiumThreeISPOnly: true,
		AnomalySensitivity:         model.AnomalySensitivityMedium,
	}
	if err := s.GetSetting("network_probe_settings", &cfg); err != nil && !errors.Is(err, ErrNotFound) {
		return model.NetworkProbeSettings{}, err
	}
	// 只有显式保存过数组才能应用。空模板撤回已托管目标，未配置时不触碰存量目标。
	cfg.ChinaISPConfigured = cfg.ChinaISPTargets != nil
	cfg.AnomalySensitivity = model.NormalizeAnomalySensitivity(cfg.AnomalySensitivity)
	cfg.DefaultSourceHostID = strings.TrimSpace(cfg.DefaultSourceHostID)
	s.cacheMu.Lock()
	if s.settingsCacheGen == gen {
		s.netProbeSettingsCached = cfg
		s.netProbeSettingsLoaded = true
	}
	s.cacheMu.Unlock()
	cfg.ChinaISPTargets = slices.Clone(cfg.ChinaISPTargets)
	return cfg, nil
}

// SaveNetworkProbeSettings 持久化平台级网络探测全局策略。
func (s *MetaStore) SaveNetworkProbeSettings(cfg model.NetworkProbeSettings) error {
	cfg.ChinaISPConfigured = cfg.ChinaISPTargets != nil
	if cfg.ChinaISPConfigured {
		targets, err := geo.NormalizeChinaISPTargets(cfg.ChinaISPTargets)
		if err != nil {
			return err
		}
		cfg.ChinaISPTargets = targets
	}
	cfg.AnomalySensitivity = model.NormalizeAnomalySensitivity(cfg.AnomalySensitivity)
	cfg.DefaultSourceHostID = strings.TrimSpace(cfg.DefaultSourceHostID)
	cfg.UpdatedAt = s.nowUTC()
	return s.SetSetting("network_probe_settings", cfg)
}

func (s *MetaStore) SaveNetProbeTarget(t *model.NetProbeTarget) error {
	if err := s.saveNetProbeTarget(s.db, t); err != nil {
		return err
	}
	s.invalidateNetProbeTargetsCache()
	return nil
}

// ApplyChinaProbeChanges 在同一事务中更新一个观测源的模板目标，保留独立时序库中的历史。
func (s *MetaStore) ApplyChinaProbeChanges(sourceID string, upsert []model.NetProbeTarget, remove []string) error {
	if len(upsert) == 0 && len(remove) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range remove {
		res, err := tx.Exec(`DELETE FROM net_probe_targets WHERE id=? AND source_host_id=? AND json_extract(data_json, '$.from_china_template')=1`, id, sourceID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.New("模板目标已变化，请刷新后重试")
		}
	}
	for i := range upsert {
		if upsert[i].SourceHostID != sourceID || !upsert[i].FromChinaTemplate {
			return errors.New("无效的模板目标")
		}
		if err := s.saveNetProbeTarget(tx, &upsert[i]); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateNetProbeTargetsCache()
	return nil
}

func (s *MetaStore) saveNetProbeTarget(exec sqlExecer, t *model.NetProbeTarget) error {
	if t.ID == "" {
		t.ID = "np_" + randHex(8)
	}
	if t.SendIntervalSec <= 0 {
		t.SendIntervalSec = 5
	}
	if t.ReportPeriodSec <= 0 {
		t.ReportPeriodSec = 15
	}
	if t.PacketsPerRound <= 0 {
		t.PacketsPerRound = 5
	}
	if t.TimeoutMs <= 0 {
		t.TimeoutMs = 2000
	}
	if t.AddressFamily == "" {
		t.AddressFamily = "ipv4"
	}
	if t.RouteMode == "" {
		t.RouteMode = model.RouteDirect
	}
	t.LegacyProbe = false
	b, err := json.Marshal(storedNetProbeTarget{NetProbeTarget: *t, FromChinaTemplate: &t.FromChinaTemplate})
	if err != nil {
		return err
	}
	now := s.nowRFC3339()
	en := 0
	if t.Enabled {
		en = 1
	}
	_, err = exec.Exec(`INSERT INTO net_probe_targets(id, source_host_id, target_host_id, enabled, data_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET source_host_id=excluded.source_host_id, target_host_id=excluded.target_host_id, enabled=excluded.enabled, data_json=excluded.data_json, updated_at=excluded.updated_at`,
		t.ID, t.SourceHostID, t.TargetHostID, en, string(b), now, now)
	if err == nil {
		t.StoredUpdate = parseTime(now)
	}
	return err
}

func (s *MetaStore) DeleteNetProbeTarget(id string) error {
	_, err := s.db.Exec(`DELETE FROM net_probe_targets WHERE id = ?`, id)
	if err == nil {
		s.invalidateNetProbeTargetsCache()
	}
	return err
}

const seededNetHealthAlertRuleKey = "seeded_rule_net_health_degraded_v1"
const netHealthSummary = "检测到链路突发性能降级（遵守全局三网高级线路开关）。"

// 旧库的预置模板会宣称已启动联动。仅对该模板做读取投影，不回写历史配置。
func projectNetworkAlertRule(r *model.AlertRule) {
	if extendedDeliveriesEnabled() || r.ID != "rule_net_health_degraded" || r.Kind != model.AlertNetHealthDegraded {
		return
	}
	if strings.HasPrefix(r.SummaryTpl, "检测到链路突发性能降级，已自动联动 ") &&
		strings.HasSuffix(r.SummaryTpl, " 运维排查根因（遵守全局三网高级线路开关）。") {
		r.SummaryTpl = netHealthSummary
	}
}

func (s *MetaStore) ensureDefaultNetHealthAlertRule() error {
	if _, err := s.GetSettingRaw(seededNetHealthAlertRuleKey); err == nil {
		return nil
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	var exists int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM alert_rules WHERE id = ?`, "rule_net_health_degraded").Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		now := s.nowUTC()
		notifyRecovery := true
		summary := netHealthSummary
		if err := s.SaveAlertRule(&model.AlertRule{
			ID:             "rule_net_health_degraded",
			Name:           "网络性能降级告警",
			Kind:           model.AlertNetHealthDegraded,
			Severity:       "warning",
			Threshold:      2,
			ForSeconds:     120,
			CooldownSec:    1800,
			NotifyRecovery: &notifyRecovery,
			SummaryTpl:     summary,
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}); err != nil {
			return err
		}
	}
	return s.SetSetting(seededNetHealthAlertRuleKey, map[string]any{
		"seeded": true,
		"at":     s.nowRFC3339(),
	})
}

// 版本 7 和 8 只在路由追踪真正可用时登记。关闭模块不会修改已有的路由记录。
func (s *MetaStore) migrateNetworkTraces() error {
	// 新建和升级共用列定义，旧服务只写入链路主键时沿用 TCP 和自动端口。
	const (
		traceProtocol = "TEXT NOT NULL DEFAULT '' CHECK(protocol IN ('','tcp','udp','icmp'))"
		traceAPort    = "INTEGER NOT NULL DEFAULT 0 CHECK(typeof(a_port)='integer' AND a_port BETWEEN 0 AND 65535)"
		traceBPort    = "INTEGER NOT NULL DEFAULT 0 CHECK(typeof(b_port)='integer' AND b_port BETWEEN 0 AND 65535)"
	)
	for _, stmt := range []string{
		// 全球链路按主机对与地址族存储。保留已移除链路的历史，删除任一主机时一并清理。
		`CREATE TABLE IF NOT EXISTS global_trace_policy (
			id INTEGER PRIMARY KEY CHECK(id=1),
			revision INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 0,
			interval_hours INTEGER NOT NULL DEFAULT 24 CHECK(interval_hours BETWEEN 1 AND 168),
			updated_ms INTEGER NOT NULL DEFAULT 0
		);`,
		`INSERT OR IGNORE INTO global_trace_policy(id) VALUES(1);`,
		`CREATE TABLE IF NOT EXISTS global_trace_public_egress (
			host_id TEXT PRIMARY KEY REFERENCES hosts(id) ON DELETE CASCADE
		) WITHOUT ROWID;`,
		`CREATE TABLE IF NOT EXISTS global_trace_links (
			a TEXT NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
			b TEXT NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
			family TEXT NOT NULL CHECK(family IN ('ipv4','ipv6')),
			protocol ` + traceProtocol + `,
			a_port ` + traceAPort + `,
			b_port ` + traceBPort + `,
			CHECK(a < b),
			PRIMARY KEY(a,b,family)
		) WITHOUT ROWID;`,
		`CREATE TABLE IF NOT EXISTS global_trace_history (
			id INTEGER PRIMARY KEY,
			a TEXT NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
			b TEXT NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
			family TEXT NOT NULL CHECK(family IN ('ipv4','ipv6')),
			collected_ms INTEGER NOT NULL,
			round_json TEXT NOT NULL,
			CHECK(a < b)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_global_trace_history_link ON global_trace_history(a,b,family,collected_ms DESC,id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_global_trace_history_time ON global_trace_history(collected_ms);`,
		// v4：中国四网 NextTrace 路由追踪历史记录表
		`CREATE TABLE IF NOT EXISTS net_traces (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			source_host_id TEXT NOT NULL,
			target_id TEXT NOT NULL DEFAULT '',
			target_name TEXT NOT NULL DEFAULT '',
			target_addr TEXT NOT NULL DEFAULT '',
			target_port INTEGER NOT NULL DEFAULT 0,
			resolved_ip TEXT NOT NULL DEFAULT '',
			iata TEXT NOT NULL DEFAULT '',
			isp TEXT NOT NULL DEFAULT '',
			family TEXT NOT NULL DEFAULT 'ipv4',
			protocol TEXT NOT NULL DEFAULT 'icmp',
			route_label TEXT NOT NULL DEFAULT '',
			route_path TEXT NOT NULL DEFAULT '',
			route_detail TEXT NOT NULL DEFAULT '',
			route_tier TEXT NOT NULL DEFAULT 'normal',
			asn_path_json TEXT NOT NULL DEFAULT '[]',
			route_signature TEXT NOT NULL DEFAULT '',
			changed_from TEXT NOT NULL DEFAULT '',
			hop_count INTEGER NOT NULL DEFAULT 0,
			final_rtt_ms REAL NOT NULL DEFAULT 0,
			success INTEGER NOT NULL DEFAULT 1,
			error TEXT NOT NULL DEFAULT '',
			hops_json TEXT NOT NULL DEFAULT '[]',
			collected_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_net_traces_key ON net_traces(source_host_id, iata, isp, family, collected_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_net_traces_time ON net_traces(collected_at DESC);`,
		// B2：路由追踪最新记录物化表（success_only: 0=全部最新, 1=最近成功），主键序直出免窗口函数与排序
		`CREATE TABLE IF NOT EXISTS net_traces_latest (
			source_host_id TEXT NOT NULL,
			family TEXT NOT NULL,
			iata TEXT NOT NULL,
			isp TEXT NOT NULL,
			success_only INTEGER NOT NULL,
			trace_id INTEGER NOT NULL,
			target_id TEXT NOT NULL DEFAULT '',
			target_name TEXT NOT NULL DEFAULT '',
			target_addr TEXT NOT NULL DEFAULT '',
			resolved_ip TEXT NOT NULL DEFAULT '',
			protocol TEXT NOT NULL DEFAULT 'icmp',
			route_label TEXT NOT NULL DEFAULT '',
			route_path TEXT NOT NULL DEFAULT '',
			route_detail TEXT NOT NULL DEFAULT '',
			route_tier TEXT NOT NULL DEFAULT 'normal',
			route_signature TEXT NOT NULL DEFAULT '',
			changed_from TEXT NOT NULL DEFAULT '',
			hop_count INTEGER NOT NULL DEFAULT 0,
			final_rtt_ms REAL NOT NULL DEFAULT 0,
			success INTEGER NOT NULL DEFAULT 1,
			error TEXT NOT NULL DEFAULT '',
			collected_at TEXT NOT NULL,
			PRIMARY KEY (success_only, source_host_id, family, iata, isp)
		) WITHOUT ROWID;`,
		`CREATE INDEX IF NOT EXISTS idx_net_traces_latest_tid ON net_traces_latest(trace_id);`,
		// IP 地理位置人工标定更正独立表（绑定规范化 IP，覆盖展示文本与 3D 地球途经坐标，不篡改原始采集记录）
		`CREATE TABLE IF NOT EXISTS ip_geo_overrides (
			ip TEXT PRIMARY KEY,
			iata TEXT NOT NULL,
			location_text TEXT NOT NULL DEFAULT '',
			lat REAL NOT NULL DEFAULT 0,
			lon REAL NOT NULL DEFAULT 0,
			updated_by TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_ip_geo_overrides_updated ON ip_geo_overrides(updated_at DESC);`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate network traces: %w", err)
		}
	}
	for _, u := range []struct{ table, col, def string }{
		{"global_trace_links", "protocol", traceProtocol},
		{"global_trace_links", "a_port", traceAPort},
		{"global_trace_links", "b_port", traceBPort},
		{"net_traces", "target_port", "INTEGER NOT NULL DEFAULT 0"},
		{"net_traces", "route_path", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureColumn(u.table, u.col, u.def); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_net_traces_changed ON net_traces(source_host_id,collected_at DESC) WHERE success=1 AND changed_from!='';`,
		`CREATE INDEX IF NOT EXISTS idx_net_traces_latest ON net_traces(source_host_id, iata, isp, family, success, collected_at DESC, id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_net_traces_missing_rp ON net_traces(id DESC) WHERE success = 1 AND route_path = '';`,
		`CREATE INDEX IF NOT EXISTS idx_net_traces_key_desc ON net_traces(source_host_id, iata, isp, family, collected_at DESC, id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_net_traces_time_desc ON net_traces(collected_at DESC, id DESC);`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("create trace index: %w", err)
		}
	}
	// 4~5.1 一次性迁移（version 8）：规范化历史路由追踪标注（CUG4837 -> CUG-4837、清理同名 changed_from、Telia -> Arelion），
	// 增加 schema_migrations 版本守卫，避免每次重启全表扫描 12MB+ net_traces。
	var v8Applied int
	_ = s.db.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE version = 8`).Scan(&v8Applied)
	if v8Applied == 0 {
		if _, err := s.db.Exec(`UPDATE net_traces
			SET route_label = CASE WHEN route_label = 'CUG4837' THEN 'CUG-4837' ELSE route_label END,
			    route_detail = REPLACE(route_detail, 'CUG4837', 'CUG-4837'),
			    route_signature = CASE
			        WHEN route_signature = 'CUG4837' THEN 'CUG-4837'
			        WHEN route_signature LIKE 'CUG4837|%' THEN 'CUG-4837' || SUBSTR(route_signature, 8)
			        ELSE route_signature
			    END
			WHERE route_label = 'CUG4837' OR route_signature = 'CUG4837' OR route_signature LIKE 'CUG4837|%'`); err != nil {
			return fmt.Errorf("migrate net_traces CUG4837 label: %w", err)
		}
		if _, err := s.db.Exec(`UPDATE net_traces SET changed_from = 'CUG-4837' WHERE changed_from = 'CUG4837'`); err != nil {
			return fmt.Errorf("migrate net_traces CUG4837 changed_from: %w", err)
		}
		if _, err := s.db.Exec(`UPDATE net_traces SET changed_from = '' WHERE changed_from != '' AND LOWER(TRIM(changed_from)) = LOWER(TRIM(route_label))`); err != nil {
			return fmt.Errorf("migrate net_traces clear same changed_from: %w", err)
		}
		if _, err := s.db.Exec(`UPDATE net_traces
			SET route_label = REPLACE(route_label, 'Telia', 'Arelion'),
			    route_path = REPLACE(route_path, 'Telia', 'Arelion'),
			    route_detail = REPLACE(route_detail, 'Telia', 'Arelion'),
			    route_signature = REPLACE(route_signature, 'Telia', 'Arelion'),
			    changed_from = REPLACE(changed_from, 'Telia', 'Arelion'),
			    hops_json = REPLACE(hops_json, '"tag":"Telia"', '"tag":"Arelion"')
			WHERE route_label LIKE '%Telia%'
			   OR route_path LIKE '%Telia%'
			   OR route_detail LIKE '%Telia%'
			   OR route_signature LIKE '%Telia%'
			   OR changed_from LIKE '%Telia%'
			   OR hops_json LIKE '%"tag":"Telia"%'`); err != nil {
			return fmt.Errorf("migrate net_traces Telia->Arelion: %w", err)
		}
	}

	// 6. 一次性迁移（version 7）：将已持久化的旧默认每跳采样次数 (2) 升级为 NextTrace CLI 标准 (3)，提升易限速骨干跳的回包成功率
	var v7Applied int
	_ = s.db.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE version = 7`).Scan(&v7Applied)
	if v7Applied == 0 {
		var cfgMap map[string]any
		if err := s.GetSetting("net_trace_config", &cfgMap); err == nil && cfgMap != nil {
			curQ := 0
			if v, ok := cfgMap["queries"].(float64); ok {
				curQ = int(v)
			}
			if curQ <= 0 || curQ == 2 {
				cfgMap["queries"] = 3
				if err := s.SetSetting("net_trace_config", cfgMap); err != nil {
					return fmt.Errorf("migrate net_trace_config queries=3: %w", err)
				}
			}
		}
	}

	// B2：一次性回填 net_traces_latest（在 v8 路由标签规范化迁移之后执行，并通过 settings 标记防空库/删库后反复全扫）
	if err := s.backfillNetTracesLatestOnce(); err != nil {
		return fmt.Errorf("backfill net_traces_latest: %w", err)
	}

	for _, version := range []int{7, 8} {
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (?, ?)`, version, s.nowRFC3339()); err != nil {
			return err
		}
	}
	return nil
}
