package storage

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

var ErrGlobalTraceConflict = errors.New("双向路由配置已更新，请重新读取后再保存")

// GetGlobalTraceConfig 在同一个读取快照中取得版本及所选链路，空配置也有一行策略。
func (s *MetaStore) GetGlobalTraceConfig() (model.GlobalTraceConfig, error) {
	cfg := model.GlobalTraceConfig{Links: []model.GlobalTraceLink{}, PublicEgressHostIDs: []string{}}
	// 两份独立选择集共用同一配置版本，避免将每个出口节点与全部链路做笛卡尔积。
	rows, err := s.ro().Query(`WITH selections(a,b,family,protocol,a_port,b_port,host_id) AS (
			SELECT a,b,family,protocol,a_port,b_port,'' FROM global_trace_links UNION ALL
			SELECT '','','','',0,0,host_id FROM global_trace_public_egress
		) SELECT p.revision,p.enabled,p.interval_hours,p.updated_ms,
		coalesce(l.a,''),coalesce(l.b,''),coalesce(l.family,''),
		coalesce(l.protocol,''),coalesce(l.a_port,0),coalesce(l.b_port,0),coalesce(l.host_id,'')
		FROM global_trace_policy p LEFT JOIN selections l ON true
		WHERE p.id=1 ORDER BY l.a,l.b,l.family,l.host_id`)
	if err != nil {
		return cfg, err
	}
	defer rows.Close()
	for rows.Next() {
		var updated int64
		var l model.GlobalTraceLink
		var hostID string
		if err := rows.Scan(&cfg.Revision, &cfg.Enabled, &cfg.IntervalHours, &updated,
			&l.A, &l.B, &l.Family, &l.Protocol, &l.APort, &l.BPort, &hostID); err != nil {
			return cfg, err
		}
		if updated > 0 {
			cfg.UpdatedAt = time.UnixMilli(updated).UTC()
		}
		if l.A != "" {
			cfg.Links = append(cfg.Links, l)
		}
		if hostID != "" {
			cfg.PublicEgressHostIDs = append(cfg.PublicEgressHostIDs, hostID)
		}
	}
	return cfg, rows.Err()
}

// SaveGlobalTraceConfig 用版本条件原子替换选择集。调度器不回写配置，避免覆盖管理员的并发修改。
func (s *MetaStore) SaveGlobalTraceConfig(cfg model.GlobalTraceConfig) (model.GlobalTraceConfig, error) {
	var zero model.GlobalTraceConfig
	if cfg.Links == nil {
		return zero, errors.New("请明确指定链路列表")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	cfg.UpdatedAt = s.nowUTC().Truncate(time.Millisecond)
	result, err := tx.Exec(`UPDATE global_trace_policy SET revision=revision+1,enabled=?,interval_hours=?,updated_ms=?
		WHERE id=1 AND revision=?`, cfg.Enabled, cfg.IntervalHours, cfg.UpdatedAt.UnixMilli(), cfg.Revision)
	if err != nil {
		return zero, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return zero, err
	} else if n != 1 {
		return zero, ErrGlobalTraceConflict
	}
	if _, err := tx.Exec(`DELETE FROM global_trace_links`); err != nil {
		return zero, err
	}
	stmt, err := tx.Prepare(`INSERT INTO global_trace_links(a,b,family,protocol,a_port,b_port) VALUES(?,?,?,?,?,?)`)
	if err != nil {
		return zero, err
	}
	defer stmt.Close()
	for _, l := range cfg.Links {
		if _, err = stmt.Exec(l.A, l.B, l.Family, l.Protocol, l.APort, l.BPort); err != nil {
			return zero, err
		}
	}
	if _, err := tx.Exec(`DELETE FROM global_trace_public_egress`); err != nil {
		return zero, err
	}
	for _, id := range cfg.PublicEgressHostIDs {
		if _, err := tx.Exec(`INSERT INTO global_trace_public_egress(host_id) VALUES(?)`, id); err != nil {
			return zero, err
		}
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	cfg.Revision++
	return cfg, nil
}

type GlobalTracePolicy struct {
	Link          model.GlobalTraceLink
	Selected      bool
	Enabled       bool
	IntervalHours int
	LastMS        int64
	PublicEgressA bool
	PublicEgressB bool
}

// GlobalTracePolicyForLink 在任务登记前以主键复核选择、间隔和最近一轮，防止候选列表被手动运行或并发更新抢先。
func (s *MetaStore) GlobalTracePolicyForLink(l model.GlobalTraceLink) (GlobalTracePolicy, error) {
	p := GlobalTracePolicy{Link: l.Key()}
	err := s.ro().QueryRow(`SELECT p.enabled,p.interval_hours,l.a IS NOT NULL,
		coalesce(l.protocol,''),coalesce(l.a_port,0),coalesce(l.b_port,0),
		EXISTS(SELECT 1 FROM global_trace_public_egress WHERE host_id=?1 AND ?3='ipv4'),
		EXISTS(SELECT 1 FROM global_trace_public_egress WHERE host_id=?2 AND ?3='ipv4'),
		COALESCE((SELECT collected_ms FROM global_trace_history WHERE a=?1 AND b=?2 AND family=?3 ORDER BY collected_ms DESC LIMIT 1),0)
		FROM global_trace_policy p LEFT JOIN global_trace_links l ON l.a=?1 AND l.b=?2 AND l.family=?3
		WHERE p.id=1`, p.Link.A, p.Link.B, p.Link.Family).Scan(&p.Enabled, &p.IntervalHours, &p.Selected,
		&p.Link.Protocol, &p.Link.APort, &p.Link.BPort, &p.PublicEgressA, &p.PublicEgressB, &p.LastMS)
	return p, err
}

// DueGlobalTraces 只返回到期链路的主键，下发前再读取最新协议和端口。
func (s *MetaStore) DueGlobalTraces(now time.Time) ([]model.GlobalTraceLink, error) {
	rows, err := s.ro().Query(`SELECT l.a,l.b,l.family,
		COALESCE((SELECT h.collected_ms FROM global_trace_history h
			WHERE h.a=l.a AND h.b=l.b AND h.family=l.family ORDER BY h.collected_ms DESC LIMIT 1),0) AS last_ms
		FROM global_trace_policy p JOIN global_trace_links l ON p.id=1
		WHERE p.enabled=1 AND last_ms <= ? - p.interval_hours*3600000
		ORDER BY last_ms,l.a,l.b,l.family`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []model.GlobalTraceLink
	for rows.Next() {
		var link model.GlobalTraceLink
		var last int64
		if err := rows.Scan(&link.A, &link.B, &link.Family, &last); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

// GlobalTraceGen 供游客快照判断全球路由历史是否有新增或清理。
func (s *MetaStore) GlobalTraceGen() uint64 {
	return s.globalTraceGen.Load()
}

// GlobalTraceHistoryRevision 不随普通采集变化，管理端可继续复用已读取的旧页。
func (s *MetaStore) GlobalTraceHistoryRevision() string {
	return s.globalHistoryRevision.Load().(string)
}

// InsertGlobalTrace 一轮一次写入，避免把不同采集时间的去回程拼在一起。
func (s *MetaStore) InsertGlobalTrace(link model.GlobalTraceLink, round model.GlobalTraceRound) error {
	round.HistoryID = 0 // 读取时以数据库主键为准，采集快照不保存主键。
	if round.CollectedAt.IsZero() {
		round.CollectedAt = s.nowUTC()
	}
	data, err := json.Marshal(round)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO global_trace_history(a,b,family,collected_ms,round_json) VALUES(?,?,?,?,?)`,
		link.A, link.B, link.Family, round.CollectedAt.UnixMilli(), string(data))
	if err == nil {
		s.globalTraceGen.Add(1)
	}
	return err
}

// GlobalTraceFamilies 按无向主机对批查仍有记录的地址族。每个对端只需两次链路索引探测，
// 不加载逐跳 JSON，也不依赖当前选择、探测协议或延迟图时间窗。
func (s *MetaStore) GlobalTraceFamilies(sourceID string, peerIDs []string) (map[string][]string, error) {
	if sourceID == "" || len(peerIDs) == 0 {
		return nil, nil
	}
	peers, err := json.Marshal(peerIDs)
	if err != nil {
		return nil, err
	}
	rows, err := s.ro().Query(`WITH peers(peer) AS (SELECT DISTINCT value FROM json_each(?2)),
		families(family) AS (VALUES ('ipv4'), ('ipv6'))
		SELECT p.peer, f.family FROM peers p CROSS JOIN families f
		WHERE EXISTS (SELECT 1 FROM global_trace_history h
			WHERE h.a=min(?1,p.peer) AND h.b=max(?1,p.peer) AND h.family=f.family)
		ORDER BY p.peer, f.family`, sourceID, string(peers))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string][]string)
	for rows.Next() {
		var peer, family string
		if err := rows.Scan(&peer, &family); err != nil {
			return nil, err
		}
		result[peer] = append(result[peer], family)
	}
	return result, rows.Err()
}

func (s *MetaStore) ListGlobalTraces(sourceID, peerID, family string, limit int) ([]model.GlobalTraceRound, error) {
	items, _, err := s.listGlobalTraces(sourceID, peerID, family, limit, "", false)
	return items, err
}

func (s *MetaStore) ListGlobalTracePage(sourceID, peerID, family string, limit int, cursor string) ([]model.GlobalTraceRound, string, error) {
	return s.listGlobalTraces(sourceID, peerID, family, limit, cursor, true)
}

func (s *MetaStore) listGlobalTraces(sourceID, peerID, family string, limit int, cursor string, paged bool) ([]model.GlobalTraceRound, string, error) {
	sourceID, peerID = strings.TrimSpace(sourceID), strings.TrimSpace(peerID)
	link := model.NewGlobalTraceLink(sourceID, peerID, family)
	if !link.Valid() {
		return nil, "", errors.New("无效的双向路由链路")
	}
	limit = traceHistoryLimit(limit)
	key := traceHistoryKey{"global", sourceID, peerID, link.Family}
	q := `SELECT id,collected_ms,round_json FROM global_trace_history WHERE a=? AND b=? AND family=?`
	args := []any{link.A, link.B, link.Family}
	if cursor != "" {
		at, id, err := key.before(cursor)
		if err != nil {
			return nil, "", err
		}
		q += ` AND (collected_ms,id)<(?,?)`
		args = append(args, at.UnixMilli(), id)
	}
	fetch := limit
	if paged {
		fetch++
	}
	q += ` ORDER BY collected_ms DESC,id DESC LIMIT ?`
	rows, err := s.ro().Query(q, append(args, fetch)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := make([]model.GlobalTraceRound, 0, limit)
	var next string
	var id, collectedMS int64
	for rows.Next() {
		if len(items) == limit {
			next = key.cursor(time.UnixMilli(collectedMS), id)
			break
		}
		var data []byte
		if err := rows.Scan(&id, &collectedMS, &data); err != nil {
			return nil, "", err
		}
		var item model.GlobalTraceRound
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, "", err
		}
		item.HistoryID = id
		// 早期记录统一使用 TCP，不能套用这条链路现在的配置。
		item.Forward.Protocol = cmp.Or(item.Forward.Protocol, "tcp")
		item.Reverse.Protocol = cmp.Or(item.Reverse.Protocol, "tcp")
		if sourceID == link.B {
			item.Forward, item.Reverse = item.Reverse, item.Forward
		}
		items = append(items, item)
	}
	return items, next, rows.Err()
}

func (s *MetaStore) PurgeGlobalTracesBefore(cutoff time.Time) error {
	res, err := s.db.Exec(`DELETE FROM global_trace_history WHERE collected_ms < ?`, cutoff.UnixMilli())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		s.globalTraceGen.Add(1)
		s.globalHistoryRevision.Store(rand.Text())
	}
	return nil
}
