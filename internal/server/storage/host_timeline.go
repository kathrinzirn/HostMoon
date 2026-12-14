package storage

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// TimelineEvent 只投影事件索引，详细输出由已有详情接口按需加载。
type TimelineEvent struct {
	TimestampMs int64              `json:"ts_ms"`
	Kind        string             `json:"kind"`
	Ref         string             `json:"ref"`
	Title       string             `json:"title"`
	Detail      string             `json:"detail,omitempty"`
	Status      string             `json:"status,omitempty"`
	Peaks       map[string]float64 `json:"peaks,omitempty"`
}

func (e TimelineEvent) Key() string { return e.Kind + ":" + e.Ref }

// TimelineEvents 先用 UTC 文本范围命中各表的时间索引，再精确到毫秒。
// RFC3339Nano 的 'Z' 比小数点大，粗选时多读首尾秒以免丢失边界。
func (s *MetaStore) TimelineEvents(ctx context.Context, host string, lo, hi int64, beforeMs int64, beforeKey string, limit int, allowed []string, includeCases bool) ([]TimelineEvent, error) {
	if beforeMs > 0 {
		hi = min(hi, beforeMs)
	}
	allowedJSON, err := json.Marshal(allowed)
	if err != nil {
		return nil, err
	}
	runScope := `EXISTS (SELECT 1 FROM step_attempts a WHERE a.run_id=r.id AND a.host_id=?1)`
	// 与 FilterTaskRunsForCaller 一致，跨主机运行的全部执行节点都必须在授权范围内。
	if allowed != nil {
		runScope += ` AND NOT EXISTS (
			WITH run_snapshots AS (SELECT r.id, r.snapshot_json), ` + runHostsCTE + `
			SELECT 1 FROM run_hosts WHERE host_id!='' AND host_id NOT IN (SELECT value FROM json_each(?9)))`
	}
	var parts []string
	for _, kind := range []string{"run_start", "run_end"} {
		col, status := "started_at", "'running'"
		if kind == "run_end" {
			col, status = "ended_at", "status"
		}
		parts = append(parts, `SELECT `+col+` AS stamp,'`+kind+`' AS kind,id AS ref,name AS title,source AS detail,`+status+` AS status
			FROM task_runs r WHERE `+col+` BETWEEN ?2 AND ?3 AND `+runScope+s.taskPolicy.runFilter)
	}
	parts = append(parts,
		`SELECT started_at,'alert_firing',id,rule_name,CASE WHEN state='firing' THEN summary ELSE coalesce(target_ref,'') END,severity
		FROM alert_incidents WHERE host_id=?1 AND started_at BETWEEN ?2 AND ?3 AND state IN ('firing','resolved')`+incidentFilter(),
		`SELECT resolved_at,'alert_resolved',id,rule_name,summary,severity
		FROM alert_incidents WHERE host_id=?1 AND resolved_at BETWEEN ?2 AND ?3 AND state='resolved'`+incidentFilter(),
		// hm:if network
		`SELECT collected_at,'route_change',CAST(id AS TEXT),target_name||' '||upper(family),changed_from||' → '||route_label,protocol
		FROM net_traces WHERE source_host_id=?1 AND collected_at BETWEEN ?2 AND ?3 AND success=1 AND changed_from!=''
		AND trim(route_label)!='' AND trim(changed_from)!=trim(route_label) COLLATE NOCASE`,
		// hm:end
	)
	// 截断亚毫秒再解析，避免 sqlite 的 subsec 四舍五入把事件移到相邻窗口。
	query := `WITH raw AS (` + strings.Join(parts, " UNION ALL ") + `), events AS (
		SELECT CAST(round(unixepoch(CASE WHEN length(stamp)>24 AND substr(stamp,-1)='Z'
			THEN substr(stamp,1,23)||'Z' ELSE stamp END,'subsec')*1000) AS INTEGER) AS ms,kind,ref,title,detail,status FROM raw`
	query += `) SELECT ms,kind,ref,substr(title,1,200),substr(detail,1,320),status FROM events
		WHERE ms BETWEEN ?4 AND ?5 AND (?6=0 OR (ms,kind||':'||ref)<(?6,?7))
		ORDER BY ms DESC,kind DESC,ref DESC LIMIT ?8`
	args := []any{host, time.UnixMilli(lo).UTC().Add(-time.Second).Format(time.RFC3339), time.UnixMilli(hi).UTC().Add(time.Second).Format(time.RFC3339),
		lo, hi, beforeMs, beforeKey, limit}
	if allowed != nil {
		args = append(args, string(allowedJSON))
	}
	rows, err := s.ro().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TimelineEvent, 0, limit)
	for rows.Next() {
		var e TimelineEvent
		if err := rows.Scan(&e.TimestampMs, &e.Kind, &e.Ref, &e.Title, &e.Detail, &e.Status); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
