package storage

import (
	"context"
	"time"

	"hostmoon/pkg/model"
)

// PendingRunKey 保留库内时间原文，避免 RFC3339Nano 往返后精度或字典序改变。
type PendingRunKey struct {
	CreatedAt time.Time
	ID        string
	Status    model.RunStatus
	stamp     string
}

// PendingRunPage 在一轮固定时间范围内由旧到新分页。相同时间再按主键排序，
// 已结案行离开结果集不会改变游标。返回的额外一行只用来判断是否还有下一页。
func (s *MetaStore) PendingRunPage(ctx context.Context, hostID string, since, until time.Time, after PendingRunKey, limit int) ([]PendingRunKey, bool, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	query := `SELECT r.created_at, r.id, r.status FROM task_runs r
		WHERE r.status IN ('outcome_unknown','interrupted','link_lost','running')
		  AND r.created_at < ?` + s.taskPolicy.runFilter
	args := []any{until.UTC().Add(time.Second).Format(time.RFC3339)}
	if !since.IsZero() {
		query += ` AND r.created_at >= ?`
		args = append(args, since.UTC().Add(-time.Second).Format(time.RFC3339))
	}
	if after.ID != "" {
		query += ` AND (r.created_at, r.id) > (?,?)`
		args = append(args, after.stamp, after.ID)
	}
	if hostID != "" {
		query += ` AND EXISTS (SELECT 1 FROM step_attempts a WHERE a.run_id=r.id AND a.host_id=?)`
		args = append(args, hostID)
	}
	query += ` ORDER BY r.created_at, r.id LIMIT ?`
	rows, err := s.ro().QueryContext(ctx, query, append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := make([]PendingRunKey, 0, limit)
	for rows.Next() {
		if len(out) == limit {
			return out, true, nil
		}
		var k PendingRunKey
		if err := rows.Scan(&k.stamp, &k.ID, &k.Status); err != nil {
			return nil, false, err
		}
		// 即使精确时间落在 SQL 放宽的一秒范围内，也要交给调用方推进游标。
		k.CreatedAt = parseTime(k.stamp)
		out = append(out, k)
	}
	return out, false, rows.Err()
}
