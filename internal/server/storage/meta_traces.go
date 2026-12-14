package storage

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

const netTracesLatestBackfillKey = "net_traces_latest_backfilled_v1"

type netTraceLatestKey struct {
	sourceHostID string
	family       string
	iata         string
	isp          string
	successOnly  int
}

func (s *MetaStore) backfillNetTracesLatestOnce() error {
	var done int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM settings WHERE key = ?`, netTracesLatestBackfillKey).Scan(&done); err == nil && done > 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var hasRows int
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM net_traces)`).Scan(&hasRows); err != nil {
		return err
	}
	if hasRows == 1 {
		if _, err := tx.Exec(`DELETE FROM net_traces_latest`); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH ranked AS (
			SELECT id, ROW_NUMBER() OVER (PARTITION BY source_host_id, iata, isp, family ORDER BY collected_at DESC, id DESC) AS rn
			FROM net_traces
		)
		INSERT INTO net_traces_latest(
			source_host_id, family, iata, isp, success_only, trace_id,
			target_id, target_name, target_addr, resolved_ip, protocol,
			route_label, route_path, route_detail, route_tier, route_signature, changed_from,
			hop_count, final_rtt_ms, success, error, collected_at
		)
		SELECT t.source_host_id, t.family, t.iata, t.isp, 0, t.id,
			t.target_id, t.target_name, t.target_addr, t.resolved_ip, t.protocol,
			t.route_label, t.route_path, t.route_detail, t.route_tier, t.route_signature, t.changed_from,
			t.hop_count, t.final_rtt_ms, t.success, t.error, t.collected_at
		FROM ranked r JOIN net_traces t ON t.id = r.id
		WHERE r.rn = 1`); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH ranked AS (
			SELECT id, ROW_NUMBER() OVER (PARTITION BY source_host_id, iata, isp, family ORDER BY collected_at DESC, id DESC) AS rn
			FROM net_traces
			WHERE success = 1
		)
		INSERT INTO net_traces_latest(
			source_host_id, family, iata, isp, success_only, trace_id,
			target_id, target_name, target_addr, resolved_ip, protocol,
			route_label, route_path, route_detail, route_tier, route_signature, changed_from,
			hop_count, final_rtt_ms, success, error, collected_at
		)
		SELECT t.source_host_id, t.family, t.iata, t.isp, 1, t.id,
			t.target_id, t.target_name, t.target_addr, t.resolved_ip, t.protocol,
			t.route_label, t.route_path, t.route_detail, t.route_tier, t.route_signature, t.changed_from,
			t.hop_count, t.final_rtt_ms, t.success, t.error, t.collected_at
		FROM ranked r JOIN net_traces t ON t.id = r.id
		WHERE r.rn = 1`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO settings(key, value_json, updated_at) VALUES (?, 'true', ?)`,
		netTracesLatestBackfillKey, s.nowRFC3339()); err != nil {
		return err
	}
	return tx.Commit()
}

func upsertNetTraceLatestTx(tx *sql.Tx, rec *model.NetTraceRecord, collectedAt string, successOnly int) error {
	_, err := tx.Exec(`INSERT INTO net_traces_latest(
		source_host_id, family, iata, isp, success_only, trace_id,
		target_id, target_name, target_addr, resolved_ip, protocol,
		route_label, route_path, route_detail, route_tier, route_signature, changed_from,
		hop_count, final_rtt_ms, success, error, collected_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(success_only, source_host_id, family, iata, isp) DO UPDATE SET
		trace_id = excluded.trace_id,
		target_id = excluded.target_id,
		target_name = excluded.target_name,
		target_addr = excluded.target_addr,
		resolved_ip = excluded.resolved_ip,
		protocol = excluded.protocol,
		route_label = excluded.route_label,
		route_path = excluded.route_path,
		route_detail = excluded.route_detail,
		route_tier = excluded.route_tier,
		route_signature = excluded.route_signature,
		changed_from = excluded.changed_from,
		hop_count = excluded.hop_count,
		final_rtt_ms = excluded.final_rtt_ms,
		success = excluded.success,
		error = excluded.error,
		collected_at = excluded.collected_at
	WHERE excluded.collected_at > net_traces_latest.collected_at
	   OR (excluded.collected_at = net_traces_latest.collected_at AND excluded.trace_id >= net_traces_latest.trace_id)`,
		rec.SourceHostID, rec.Family, rec.IATA, rec.ISP, successOnly, rec.ID,
		rec.TargetID, rec.TargetName, rec.TargetAddr, rec.ResolvedIP, rec.Protocol,
		rec.RouteLabel, rec.RoutePath, rec.RouteDetail, rec.RouteTier, rec.RouteSignature, rec.ChangedFrom,
		rec.HopCount, rec.FinalRTTMs, boolInt(rec.Success), rec.Error, collectedAt,
	)
	return err
}

func recomputeNetTraceLatestEntriesTx(tx *sql.Tx, keys []netTraceLatestKey) error {
	if len(keys) == 0 {
		return nil
	}
	for _, k := range keys {
		if _, err := tx.Exec(`DELETE FROM net_traces_latest WHERE success_only = ? AND source_host_id = ? AND family = ? AND iata = ? AND isp = ?`,
			k.successOnly, k.sourceHostID, k.family, k.iata, k.isp); err != nil {
			return err
		}
		q := `INSERT INTO net_traces_latest(
			source_host_id, family, iata, isp, success_only, trace_id,
			target_id, target_name, target_addr, resolved_ip, protocol,
			route_label, route_path, route_detail, route_tier, route_signature, changed_from,
			hop_count, final_rtt_ms, success, error, collected_at
		)
		SELECT source_host_id, family, iata, isp, ?, id,
			target_id, target_name, target_addr, resolved_ip, protocol,
			route_label, route_path, route_detail, route_tier, route_signature, changed_from,
			hop_count, final_rtt_ms, success, error, collected_at
		FROM net_traces
		WHERE source_host_id = ? AND family = ? AND iata = ? AND isp = ?`
		if k.successOnly == 1 {
			q += ` AND success = 1`
		}
		q += ` ORDER BY collected_at DESC, id DESC LIMIT 1`
		if _, err := tx.Exec(q, k.successOnly, k.sourceHostID, k.family, k.iata, k.isp); err != nil {
			return err
		}
	}
	return nil
}

func (s *MetaStore) deleteNetTracesBatched(whereSQL string, args ...any) (int64, error) {
	const batchSize = 500
	var total int64
	selSQL := `SELECT id FROM net_traces WHERE ` + whereSQL + ` LIMIT ?`
	selArgs := make([]any, len(args)+1)
	copy(selArgs, args)
	selArgs[len(args)] = batchSize
	for {
		tx, err := s.db.Begin()
		if err != nil {
			return total, err
		}
		rows, err := tx.Query(selSQL, selArgs...)
		if err != nil {
			_ = tx.Rollback()
			return total, err
		}
		ids := make([]int64, 0, batchSize)
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				_ = tx.Rollback()
				return total, err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			_ = tx.Rollback()
			return total, err
		}
		_ = rows.Close()
		if len(ids) == 0 {
			_ = tx.Rollback()
			break
		}

		placeholders := `?` + strings.Repeat(`,?`, len(ids)-1)
		idArgs := make([]any, len(ids))
		for i, id := range ids {
			idArgs[i] = id
		}
		affRows, err := tx.Query(`SELECT source_host_id, family, iata, isp, success_only FROM net_traces_latest WHERE trace_id IN (`+placeholders+`)`, idArgs...)
		if err != nil {
			_ = tx.Rollback()
			return total, err
		}
		var affected []netTraceLatestKey
		for affRows.Next() {
			var k netTraceLatestKey
			if err := affRows.Scan(&k.sourceHostID, &k.family, &k.iata, &k.isp, &k.successOnly); err != nil {
				_ = affRows.Close()
				_ = tx.Rollback()
				return total, err
			}
			affected = append(affected, k)
		}
		if err := affRows.Err(); err != nil {
			_ = affRows.Close()
			_ = tx.Rollback()
			return total, err
		}
		_ = affRows.Close()

		res, err := tx.Exec(`DELETE FROM net_traces WHERE id IN (`+placeholders+`)`, idArgs...)
		if err != nil {
			_ = tx.Rollback()
			return total, err
		}
		n, _ := res.RowsAffected()
		if len(affected) > 0 {
			if err := recomputeNetTraceLatestEntriesTx(tx, affected); err != nil {
				_ = tx.Rollback()
				return total, err
			}
		}
		if err := tx.Commit(); err != nil {
			return total, err
		}
		if n > 0 {
			s.traceHistoryRevision.Store(rand.Text())
		}
		total += n
		if len(ids) < batchSize {
			break
		}
	}
	if total > 0 {
		s.traceGen.Add(1)
	}
	return total, nil
}

func (s *MetaStore) InsertNetTrace(rec *model.NetTraceRecord) error {
	if rec.CollectedAt.IsZero() {
		rec.CollectedAt = s.nowUTC()
	}
	colAt := rec.CollectedAt.UTC().Format(time.RFC3339Nano)
	asnRaw, _ := json.Marshal(rec.ASNPath)
	hopsRaw, _ := json.Marshal(rec.Hops)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`INSERT INTO net_traces(
		source_host_id, target_id, target_name, target_addr, target_port, resolved_ip,
		iata, isp, family, protocol,
		route_label, route_path, route_detail, route_tier, asn_path_json, route_signature, changed_from,
		hop_count, final_rtt_ms, success, error, hops_json, collected_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.SourceHostID, rec.TargetID, rec.TargetName, rec.TargetAddr, rec.TargetPort, rec.ResolvedIP,
		rec.IATA, rec.ISP, rec.Family, rec.Protocol,
		rec.RouteLabel, rec.RoutePath, rec.RouteDetail, rec.RouteTier, string(asnRaw), rec.RouteSignature, rec.ChangedFrom,
		rec.HopCount, rec.FinalRTTMs, boolInt(rec.Success), rec.Error, string(hopsRaw),
		colAt,
	)
	if err != nil {
		return err
	}
	// 只有事务提交后的主键才能作为单线追踪已落库的凭证。
	stored := *rec
	stored.ID, err = res.LastInsertId()
	if err != nil {
		return err
	}
	if err := upsertNetTraceLatestTx(tx, &stored, colAt, 0); err != nil {
		return err
	}
	if rec.Success {
		if err := upsertNetTraceLatestTx(tx, &stored, colAt, 1); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	rec.ID = stored.ID
	s.traceGen.Add(1)
	return nil
}

func scanNetTrace(row interface{ Scan(dest ...any) error }, includeHops bool) (*model.NetTraceRecord, error) {
	var r model.NetTraceRecord
	var asnJSON, hopsJSON, collectedAt string
	var okInt int
	if err := row.Scan(
		&r.ID, &r.SourceHostID, &r.TargetID, &r.TargetName, &r.TargetAddr, &r.TargetPort, &r.ResolvedIP,
		&r.IATA, &r.ISP, &r.Family, &r.Protocol,
		&r.RouteLabel, &r.RoutePath, &r.RouteDetail, &r.RouteTier, &asnJSON, &r.RouteSignature, &r.ChangedFrom,
		&r.HopCount, &r.FinalRTTMs, &okInt, &r.Error, &hopsJSON, &collectedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.Success = okInt != 0
	r.CollectedAt = parseTime(collectedAt)
	_ = json.Unmarshal([]byte(asnJSON), &r.ASNPath)
	if r.ASNPath == nil {
		r.ASNPath = []string{}
	}
	if includeHops {
		_ = json.Unmarshal([]byte(hopsJSON), &r.Hops)
		if r.Hops == nil {
			r.Hops = []model.TraceHop{}
		}
	}
	return &r, nil
}

const traceSelectCols = `id, source_host_id, target_id, target_name, target_addr, target_port, resolved_ip,
	iata, isp, family, protocol,
	route_label, route_path, route_detail, route_tier, asn_path_json, route_signature, changed_from,
	hop_count, final_rtt_ms, success, error, hops_json, collected_at`

// GetLatestSuccessNetTraceForKey 返回同一源节点到同一城市/运营商/协议族最近一次成功的路由记录（命中 net_traces_latest 主键点查，跳过大列 hops_json）。
func (s *MetaStore) GetLatestSuccessNetTraceForKey(sourceHostID, iata, isp, family string) (*model.NetTraceRecord, error) {
	row := s.ro().QueryRow(`SELECT t.id, t.source_host_id, t.target_id, t.target_name, t.target_addr, t.target_port, t.resolved_ip,
		t.iata, t.isp, t.family, t.protocol,
		t.route_label, t.route_path, t.route_detail, t.route_tier, t.asn_path_json, t.route_signature, t.changed_from,
		t.hop_count, t.final_rtt_ms, t.success, t.error, '' AS hops_json, t.collected_at
		FROM net_traces_latest l JOIN net_traces t ON t.id = l.trace_id
		WHERE l.success_only=1 AND l.source_host_id=? AND l.family=? AND l.iata=? AND l.isp=?`,
		sourceHostID, family, iata, isp,
	)
	return scanNetTrace(row, false)
}

// ListLatestNetTraceSummaries 直接按 WITHOUT ROWID 主键序扫描 net_traces_latest 摘要列，零回表、零窗口函数、零排序。
func (s *MetaStore) ListLatestNetTraceSummaries(sourceHostID string) ([]model.NetTraceRecord, error) {
	var rows *sql.Rows
	var err error
	if sourceHostID != "" {
		rows, err = s.ro().Query(`SELECT trace_id, source_host_id, target_id, target_name, target_addr, resolved_ip,
				iata, isp, family, protocol,
				route_label, route_path, route_detail, route_tier, route_signature, changed_from,
				hop_count, final_rtt_ms, success, error, collected_at
			FROM net_traces_latest
			WHERE success_only = 0 AND source_host_id = ?
			ORDER BY family ASC, iata ASC, isp ASC`, sourceHostID)
	} else {
		rows, err = s.ro().Query(`SELECT trace_id, source_host_id, target_id, target_name, target_addr, resolved_ip,
				iata, isp, family, protocol,
				route_label, route_path, route_detail, route_tier, route_signature, changed_from,
				hop_count, final_rtt_ms, success, error, collected_at
			FROM net_traces_latest
			WHERE success_only = 0
			ORDER BY source_host_id ASC, family ASC, iata ASC, isp ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.NetTraceRecord, 0)
	for rows.Next() {
		var r model.NetTraceRecord
		var succ int
		var colAt string
		if err := rows.Scan(
			&r.ID, &r.SourceHostID, &r.TargetID, &r.TargetName, &r.TargetAddr, &r.ResolvedIP,
			&r.IATA, &r.ISP, &r.Family, &r.Protocol,
			&r.RouteLabel, &r.RoutePath, &r.RouteDetail, &r.RouteTier, &r.RouteSignature, &r.ChangedFrom,
			&r.HopCount, &r.FinalRTTMs, &succ, &r.Error, &colAt,
		); err != nil {
			return nil, err
		}
		r.Success = succ == 1
		if t, perr := time.Parse(time.RFC3339Nano, colAt); perr == nil {
			r.CollectedAt = t
		} else if t2, perr2 := time.Parse(time.RFC3339, colAt); perr2 == nil {
			r.CollectedAt = t2
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListLatestNetTraces 返回指定观测源下每个 (iata, isp, family) 组合的最新一条追踪记录（通过 net_traces_latest 主键回表）。
func (s *MetaStore) ListLatestNetTraces(sourceHostID string) ([]model.NetTraceRecord, error) {
	var rows *sql.Rows
	var err error
	if sourceHostID != "" {
		rows, err = s.ro().Query(`SELECT t.id, t.source_host_id, t.target_id, t.target_name, t.target_addr, t.target_port, t.resolved_ip,
				t.iata, t.isp, t.family, t.protocol,
				t.route_label, t.route_path, t.route_detail, t.route_tier, t.asn_path_json, t.route_signature, t.changed_from,
				t.hop_count, t.final_rtt_ms, t.success, t.error, t.hops_json, t.collected_at
			FROM net_traces_latest l JOIN net_traces t ON t.id = l.trace_id
			WHERE l.success_only = 0 AND l.source_host_id = ?
			ORDER BY l.family ASC, l.iata ASC, l.isp ASC`, sourceHostID)
	} else {
		rows, err = s.ro().Query(`SELECT t.id, t.source_host_id, t.target_id, t.target_name, t.target_addr, t.target_port, t.resolved_ip,
				t.iata, t.isp, t.family, t.protocol,
				t.route_label, t.route_path, t.route_detail, t.route_tier, t.asn_path_json, t.route_signature, t.changed_from,
				t.hop_count, t.final_rtt_ms, t.success, t.error, t.hops_json, t.collected_at
			FROM net_traces_latest l JOIN net_traces t ON t.id = l.trace_id
			WHERE l.success_only = 0
			ORDER BY l.source_host_id ASC, l.family ASC, l.iata ASC, l.isp ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.NetTraceRecord, 0)
	for rows.Next() {
		r, err := scanNetTrace(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// ListLatestSuccessNetTraces 返回指定观测源下每个 (iata, isp, family) 组合最近一次成功的追踪记录（通过 net_traces_latest 主键回表）。
// 用于在链路突发中断导致最新一次路由追踪失败时，仍能稳定保留既有 route_tier 与脱敏途经点。
func (s *MetaStore) ListLatestSuccessNetTraces(sourceHostID string) ([]model.NetTraceRecord, error) {
	var rows *sql.Rows
	var err error
	if sourceHostID != "" {
		rows, err = s.ro().Query(`SELECT t.id, t.source_host_id, t.target_id, t.target_name, t.target_addr, t.target_port, t.resolved_ip,
				t.iata, t.isp, t.family, t.protocol,
				t.route_label, t.route_path, t.route_detail, t.route_tier, t.asn_path_json, t.route_signature, t.changed_from,
				t.hop_count, t.final_rtt_ms, t.success, t.error, t.hops_json, t.collected_at
			FROM net_traces_latest l JOIN net_traces t ON t.id = l.trace_id
			WHERE l.success_only = 1 AND l.source_host_id = ?
			ORDER BY l.family ASC, l.iata ASC, l.isp ASC`, sourceHostID)
	} else {
		rows, err = s.ro().Query(`SELECT t.id, t.source_host_id, t.target_id, t.target_name, t.target_addr, t.target_port, t.resolved_ip,
				t.iata, t.isp, t.family, t.protocol,
				t.route_label, t.route_path, t.route_detail, t.route_tier, t.asn_path_json, t.route_signature, t.changed_from,
				t.hop_count, t.final_rtt_ms, t.success, t.error, t.hops_json, t.collected_at
			FROM net_traces_latest l JOIN net_traces t ON t.id = l.trace_id
			WHERE l.success_only = 1
			ORDER BY l.source_host_id ASC, l.family ASC, l.iata ASC, l.isp ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.NetTraceRecord, 0)
	for rows.Next() {
		r, err := scanNetTrace(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// NetTraceHistoryRevision 只用于判断管理端已缓存的四网旧页是否应重新读取。
func (s *MetaStore) NetTraceHistoryRevision() string {
	return s.traceHistoryRevision.Load().(string)
}

func traceHistoryLimit(limit int) int {
	if limit <= 0 || limit > 100 {
		return 30
	}
	return limit
}

// traceHistoryKey 将游标绑定到具体方向和线路。摘要只校验查询条件与分页位置，
// 不代表访问权限。每页仍须按当前调用方鉴权并在 SQL 中限定线路。
type traceHistoryKey []string

var errTraceCursor = errors.New("路由历史游标无效，请使用同一线路上一页返回的 next_cursor")

func (key traceHistoryKey) cursor(at time.Time, id int64) string {
	pos := at.UTC().Format(time.RFC3339Nano) + "\n" + strconv.FormatInt(id, 10)
	raw, _ := json.Marshal([]any{key, pos})
	sum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%s\n%x", pos, sum[:12]))
}

func (key traceHistoryKey) before(cursor string) (time.Time, int64, error) {
	if len(cursor) > 128 {
		return time.Time{}, 0, errTraceCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	stamp, rest, _ := strings.Cut(string(raw), "\n")
	rowID, _, _ := strings.Cut(rest, "\n")
	at, timeErr := time.Parse(time.RFC3339Nano, stamp)
	id, idErr := strconv.ParseInt(rowID, 10, 64)
	if err != nil || timeErr != nil || idErr != nil || id <= 0 || cursor != key.cursor(at, id) {
		return time.Time{}, 0, errTraceCursor
	}
	return at, id, nil
}

type NetTraceHistoryQuery struct {
	SourceHostID string
	IATA         string
	ISP          string
	Family       string
	Limit        int
	Cursor       string
}

func (q NetTraceHistoryQuery) SingleRoute() bool {
	return q.SourceHostID != "" && q.IATA != "" && q.ISP != "" && (q.Family == "ipv4" || q.Family == "ipv6")
}

// ListNetTraceHistory 按源节点 + 城市 + 运营商 + 协议族查询历史留存路由记录（含完整逐跳数据）。
func (s *MetaStore) ListNetTraceHistory(sourceHostID, iata, isp, family string, limit int) ([]model.NetTraceRecord, error) {
	req := NetTraceHistoryQuery{SourceHostID: sourceHostID, IATA: iata, ISP: isp, Family: family, Limit: limit}
	items, _, err := s.listNetTraceHistory(req, nil, nil, "", false)
	return items, err
}

// ListNetTraceHistoryPage 只有单条线路可翻页。allowedSources 为 nil 时不限源，空切片不匹配任何源。
func (s *MetaStore) ListNetTraceHistoryPage(req NetTraceHistoryQuery, allowedSources []string) ([]model.NetTraceRecord, string, error) {
	return s.listNetTraceHistory(req, allowedSources, nil, "", req.SingleRoute())
}

// ListNetTraceHistoryForTarget 先按当前 TCP 目标过滤，再取最近的记录。
// 旧目标或无 ID 的历史即使城市、运营商、地址族都相同，也不属于当前公开目标。
func (s *MetaStore) ListNetTraceHistoryForTarget(t model.NetProbeTarget, legacyICMPID string, limit int) ([]model.NetTraceRecord, error) {
	iata, isp := strings.ToUpper(strings.TrimSpace(t.IATA)), strings.TrimSpace(t.ISP)
	family := strings.ToLower(strings.TrimSpace(t.AddressFamily))
	if family == "" {
		family = "ipv4"
	}
	if t.SourceHostID == "" || t.ID == "" || strings.TrimSpace(t.TargetAddr) == "" || t.Protocol != model.ProbeTCP || t.TargetPort < 1 || t.TargetPort > 65535 ||
		iata == "" || isp == "" || (family != "ipv4" && family != "ipv6") {
		return nil, errors.New("无效的四网 TCP 追踪目标")
	}
	req := NetTraceHistoryQuery{SourceHostID: t.SourceHostID, IATA: iata, ISP: isp, Family: family, Limit: limit}
	items, _, err := s.listNetTraceHistory(req, nil, &t, legacyICMPID, false)
	return items, err
}

func (s *MetaStore) listNetTraceHistory(req NetTraceHistoryQuery, allowedSources []string, target *model.NetProbeTarget, legacyICMPID string, paged bool) ([]model.NetTraceRecord, string, error) {
	limit := traceHistoryLimit(req.Limit)
	q := `SELECT ` + traceSelectCols + ` FROM net_traces WHERE 1=1`
	var args []any
	if req.SourceHostID != "" {
		q += ` AND source_host_id=?`
		args = append(args, req.SourceHostID)
	}
	if allowedSources != nil {
		raw, _ := json.Marshal(allowedSources)
		q += ` AND source_host_id IN (SELECT value FROM json_each(?))`
		args = append(args, string(raw))
	}
	if req.IATA != "" {
		q += ` AND iata=?`
		args = append(args, req.IATA)
	}
	if req.ISP != "" {
		q += ` AND isp=?`
		args = append(args, req.ISP)
	}
	if req.Family != "" {
		q += ` AND family=?`
		args = append(args, req.Family)
	}
	if target != nil {
		// 旧记录未保存端口，只有在目标最后一次更新后采集的记录才可归入当前入口。
		q += ` AND target_addr=? AND protocol='tcp' AND (
			(target_id=? AND (target_port=? OR (target_port=0 AND julianday(collected_at) >=
				(SELECT julianday(updated_at) FROM net_probe_targets WHERE id=?))))`
		args = append(args, strings.TrimSpace(target.TargetAddr), target.ID, target.TargetPort, target.ID)
		if legacyICMPID != "" {
			// 旧采集器曾使用同组首个 ICMP 目标的 ID 下发 TCP 路由。仅接受两项均未再修改的旧记录。
			q += ` OR (target_id=? AND target_port=0 AND julianday(collected_at)>=
				(SELECT max(julianday(updated_at)) FROM net_probe_targets WHERE id IN (?,?) HAVING count(*)=2))`
			args = append(args, legacyICMPID, target.ID, legacyICMPID)
		}
		q += ")"
	}
	key := traceHistoryKey{"china", req.SourceHostID, req.IATA, req.ISP, req.Family}
	if req.Cursor != "" {
		if !paged {
			return nil, "", errTraceCursor
		}
		at, id, err := key.before(req.Cursor)
		if err != nil {
			return nil, "", err
		}
		// 先按整秒用索引收窄范围，再精确比较纳秒和主键。
		q += ` AND collected_at<=? AND (rtrim(collected_at,'Z'),id)<(?,?)`
		args = append(args, at.Format(time.RFC3339), strings.TrimSuffix(at.Format(time.RFC3339Nano), "Z"), id)
	}
	if paged {
		// UTC RFC3339Nano 的末尾 Z 会颠倒同一秒内不同精度的记录。
		// 先按线路索引找到本页末尾所在的整秒，连同该秒的所有候选一起精排，
		// 避免每页都读取整条线路的历史逐跳 JSON。
		q = `WITH candidates AS NOT MATERIALIZED (` + q + `)
			SELECT * FROM candidates WHERE collected_at >= (
				SELECT substr(min(collected_at),1,19) FROM (
					SELECT collected_at FROM candidates ORDER BY collected_at DESC LIMIT ?
				)
			) ORDER BY rtrim(collected_at,'Z') DESC, id DESC LIMIT ?`
		args = append(args, limit+1, limit+1)
	} else {
		q += ` ORDER BY collected_at DESC, id DESC LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.ro().Query(q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := make([]model.NetTraceRecord, 0, limit)
	var next string
	for rows.Next() {
		if len(out) == limit {
			last := out[limit-1]
			next = key.cursor(last.CollectedAt, last.ID)
			break
		}
		r, err := scanNetTrace(rows, true)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *r)
	}
	return out, next, rows.Err()
}

func (s *MetaStore) PurgeOldNetTraces(keepDays int) (int64, error) {
	if keepDays <= 0 {
		keepDays = 90
	}
	cutoff := s.nowUTC().Add(-time.Duration(keepDays) * 24 * time.Hour).Format(time.RFC3339Nano)
	return s.deleteNetTracesBatched(`collected_at < ?`, cutoff)
}

// DeleteTransientFailedNetTraces 幂等清理历史上因 Agent 重启或控制面热切换产生的传输层瞬断假失败记录，
// 避免此类空壳失败记录覆盖历史有效路由展示。
func (s *MetaStore) DeleteTransientFailedNetTraces() (int64, error) {
	return s.deleteNetTracesBatched(`success = 0 AND (
		error LIKE '路由追踪执行失败: agent offline%'
		OR error LIKE '路由追踪执行失败: EOF%'
		OR error LIKE '路由追踪执行失败: unexpected EOF%'
		OR error LIKE '路由追踪执行失败: context canceled%'
		OR LOWER(error) LIKE '路由追踪执行失败:%broken pipe%'
		OR LOWER(error) LIKE '路由追踪执行失败:%connection reset%'
		OR LOWER(error) LIKE '路由追踪执行失败:%session shutdown%'
		OR LOWER(error) LIKE '路由追踪执行失败:%stream closed%'
		OR LOWER(error) LIKE '路由追踪执行失败:%use of closed network connection%'
	)`)
}

// DeleteUnsupportedFamilyFailedNetTraces 清理无对应协议栈节点上历史残留的失败追踪记录（绝不删除成功记录）。
func (s *MetaStore) DeleteUnsupportedFamilyFailedNetTraces(sourceHostID, family string) (int64, error) {
	if sourceHostID == "" || (family != "ipv4" && family != "ipv6") {
		return 0, nil
	}
	return s.deleteNetTracesBatched(`source_host_id = ? AND family = ? AND success = 0`, sourceHostID, family)
}

// ListNetTracesMissingRoutePath 查询尚未填充完整 route_path 的成功历史追踪记录（用于升级后一次性精准回填）。
func (s *MetaStore) ListNetTracesMissingRoutePath(limit int) ([]model.NetTraceRecord, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := s.ro().Query(`SELECT `+traceSelectCols+` FROM net_traces
		WHERE success = 1 AND route_path = ''
		ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.NetTraceRecord, 0)
	for rows.Next() {
		r, err := scanNetTrace(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// BatchUpdateNetTraceRoutePaths 在单事务内批量回填历史记录的 route_path 字段。
func (s *MetaStore) BatchUpdateNetTraceRoutePaths(updates map[int64]string) error {
	if len(updates) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE net_traces SET route_path = ? WHERE id = ? AND route_path = ''`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	latestStmt, err := tx.Prepare(`UPDATE net_traces_latest SET route_path = ? WHERE trace_id = ? AND route_path = ''`)
	if err != nil {
		return err
	}
	defer latestStmt.Close()
	for id, rp := range updates {
		if _, err := stmt.Exec(rp, id); err != nil {
			return err
		}
		if _, err := latestStmt.Exec(rp, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ==================== IP 地理位置人工标定更正（ip_geo_overrides） ====================

// ListIPGeoOverrides 按最近更新时间倒序返回全部已人工标定的 IP 位置映射。
func (s *MetaStore) ListIPGeoOverrides() ([]model.IPGeoOverride, error) {
	rows, err := s.ro().Query(`SELECT ip, iata, location_text, lat, lon, updated_by, updated_at
		FROM ip_geo_overrides ORDER BY updated_at DESC, ip ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.IPGeoOverride, 0)
	for rows.Next() {
		var ov model.IPGeoOverride
		var upd string
		if err := rows.Scan(&ov.IP, &ov.IATA, &ov.LocationText, &ov.Lat, &ov.Lon, &ov.UpdatedBy, &upd); err != nil {
			return nil, err
		}
		if t, pErr := time.Parse(time.RFC3339Nano, upd); pErr == nil {
			ov.UpdatedAt = t
		}
		out = append(out, ov)
	}
	return out, rows.Err()
}

// GetIPGeoOverrideMap 返回以规范化 IP 为键的人工位置标定映射表（供逐跳展示与地球途经点实时叠加）。
func (s *MetaStore) GetIPGeoOverrideMap() (map[string]model.IPGeoOverride, error) {
	list, err := s.ListIPGeoOverrides()
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	m := make(map[string]model.IPGeoOverride, len(list))
	for _, ov := range list {
		if norm, ok := model.NormalizeOverrideIP(ov.IP); ok {
			m[norm] = ov
		} else if ov.IP != "" {
			m[ov.IP] = ov
		}
	}
	return m, nil
}

// UpsertIPGeoOverride 新增或更新指定 IP 的人工地理位置标定（独立存储，不修改原始 net_traces 记录）。
func (s *MetaStore) UpsertIPGeoOverride(ov *model.IPGeoOverride) error {
	if ov == nil {
		return errors.New("nil ip geo override")
	}
	normIP, ok := model.NormalizeOverrideIP(ov.IP)
	if !ok {
		return fmt.Errorf("无效的 IP 地址: %q", ov.IP)
	}
	iata := strings.ToUpper(strings.TrimSpace(ov.IATA))
	if iata == "" {
		return errors.New("IATA 机场代码不能为空")
	}
	ov.IP = normIP
	ov.IATA = iata
	ov.LocationText = strings.TrimSpace(ov.LocationText)
	if ov.UpdatedAt.IsZero() {
		ov.UpdatedAt = s.nowUTC()
	}
	_, err := s.db.Exec(`INSERT INTO ip_geo_overrides(ip, iata, location_text, lat, lon, updated_by, updated_at)
		VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(ip) DO UPDATE SET
			iata = excluded.iata,
			location_text = excluded.location_text,
			lat = excluded.lat,
			lon = excluded.lon,
			updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`,
		ov.IP, ov.IATA, ov.LocationText, ov.Lat, ov.Lon, ov.UpdatedBy,
		ov.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err == nil {
		s.traceGen.Add(1)
		s.traceHistoryRevision.Store(rand.Text())
		s.globalHistoryRevision.Store(rand.Text())
	}
	return err
}

// DeleteIPGeoOverride 删除指定 IP 的人工地理位置标定，恢复原始 GeoIP 展示与路由坐标。
func (s *MetaStore) DeleteIPGeoOverride(rawIP string) (bool, error) {
	normIP, ok := model.NormalizeOverrideIP(rawIP)
	if !ok {
		return false, fmt.Errorf("无效的 IP 地址: %q", rawIP)
	}
	res, err := s.db.Exec(`DELETE FROM ip_geo_overrides WHERE ip = ?`, normIP)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.traceGen.Add(1)
		s.traceHistoryRevision.Store(rand.Text())
		s.globalHistoryRevision.Store(rand.Text())
	}
	return n > 0, nil
}
