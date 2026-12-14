package storage

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

const incidentColumns = "id, rule_id, rule_name, rule_kind, host_id, host_name, target_ref, severity, state, version, value, summary, context_json, causation_id, ack_by, ack_at, started_at, last_eval_at, resolved_at"

type IncidentQuery struct {
	State  string `json:"state"`
	Paged  bool   `json:"paged"`
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor"`
	HostID string `json:"host_id"`
}

type IncidentPage struct {
	Items    []model.AlertIncident `json:"items"`
	Total    int                   `json:"total"`
	All      int                   `json:"all_count"`
	Firing   int                   `json:"firing"`
	Unacked  int                   `json:"unacked_firing"`
	Pending  int                   `json:"pending"`
	Resolved int                   `json:"resolved"`
	Next     string                `json:"next_cursor,omitempty"`
}

// 切换构建后，规则、历史统计和通知队列使用同一范围。kind 只接受内部 SQL 表达式。
func alertKindFilter(kind string) string {
	filter := ""
	if !model.NetworkEnabled() {
		filter += " AND " + kind + " NOT GLOB 'net_*'"
	}
	if !model.ServiceProbeEnabled() {
		filter += " AND " + kind + " != '" + string(model.AlertServiceDown) + "'"
	}
	if !model.AutomationEnabled() {
		filter += " AND " + kind + " != '" + string(model.AlertTaskFailed) + "'"
	}
	return filter
}

func incidentFilter() string {
	return alertKindFilter("rule_kind")
}

// nil 表示全局，非 nil 的空集合不匹配任何主机。
func incidentScope(ids []string) (string, []any) {
	if ids == nil {
		return "1" + incidentFilter(), nil
	}
	if len(ids) == 1 {
		return "host_id=?" + incidentFilter(), []any{ids[0]}
	}
	raw, _ := json.Marshal(ids)
	return "host_id IN (SELECT value FROM json_each(?))" + incidentFilter(), []any{string(raw)}
}

func (s *MetaStore) CountFiringIncidents(ids []string) (int, error) {
	cond, args := incidentScope(ids)
	var count int
	err := s.ro().QueryRow("SELECT count(*) FROM alert_incidents WHERE state='firing' AND "+cond, args...).Scan(&count)
	return count, err
}

func (s *MetaStore) IncidentPage(q IncidentQuery, ids []string) (IncidentPage, error) {
	page := IncidentPage{Items: []model.AlertIncident{}}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	if q.Limit > 200 {
		q.Limit = 200
	}
	cond, args := incidentScope(ids)
	tx, err := s.ro().Begin()
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	match := "1"
	switch q.State {
	case "":
	case "firing", "resolved", "notified", "pending":
		match = "state='" + q.State + "'"
		if q.Paged {
			if q.State == "firing" {
				match = "state IN ('pending','firing')"
			}
			if q.State == "resolved" {
				match = "state IN ('resolved','notified')"
			}
		}
	default:
		return page, errors.New("无效的告警事件状态")
	}
	if q.Paged {
		err = tx.QueryRow(`SELECT count(*),count(*) FILTER(WHERE state='firing'),
   count(*) FILTER(WHERE state='firing' AND coalesce(ack_by,'')=''),count(*) FILTER(WHERE state='pending'),
   count(*) FILTER(WHERE state IN ('resolved','notified')),count(*) FILTER(WHERE `+match+`)
   FROM alert_incidents WHERE `+cond, args...).Scan(&page.All, &page.Firing, &page.Unacked, &page.Pending, &page.Resolved, &page.Total)
		if err != nil {
			return page, err
		}
	}
	cond += " AND " + match
	if q.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		ts, id, ok := strings.Cut(string(raw), "\n")
		if _, te := time.Parse(time.RFC3339, ts); err != nil || te != nil || !ok || id == "" {
			return page, errors.New("无效的告警游标")
		}
		cond += " AND (started_at,id)<(?,?)"
		args = append(args, ts, id)
	}
	rows, err := tx.Query("SELECT "+incidentColumns+" FROM alert_incidents WHERE "+cond+" ORDER BY started_at DESC,id DESC LIMIT ?", append(args, q.Limit+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Items) == q.Limit {
			last := page.Items[q.Limit-1]
			page.Next = base64.RawURLEncoding.EncodeToString([]byte(last.StartedAt.UTC().Format(time.RFC3339) + "\n" + last.ID))
			break
		}
		inc, err := scanIncidentRow(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, *inc)
	}
	return page, rows.Err()
}
