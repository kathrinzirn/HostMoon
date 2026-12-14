package storage

import (
	"database/sql"
	"time"

	"hostmoon/pkg/model"
)

// RecoverTaskRuns 只在调度器启动时调用。历史查询的分页上限不适用于恢复队列。
// 旧版本即便写 running 失败也可能已下发，所以有执行痕迹的 queued 同样只允许对账。
// 曾存在回执未写入却标记成功的记录。仅复查最后一次尝试还在 running 的异常成功项。
func (s *MetaStore) RecoverTaskRuns() (queued, unknown []string, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`UPDATE task_runs SET status='outcome_unknown', ended_at=?,
		error='execution receipt unconfirmed; awaiting agent reconcile'
		WHERE (status='running' OR (status='queued' AND
		  (started_at IS NOT NULL OR ended_at IS NOT NULL OR EXISTS (
		    SELECT 1 FROM step_attempts WHERE run_id=task_runs.id)))
		  OR (status='success' AND created_at>=? AND EXISTS (
		    SELECT 1 FROM step_attempts a WHERE a.run_id=task_runs.id AND a.status='running'
		      AND NOT EXISTS (SELECT 1 FROM step_attempts b WHERE b.run_id=a.run_id
		        AND b.step_index=a.step_index AND b.host_id=a.host_id AND (b.attempt,b.id)>(a.attempt,a.id))))
		)`+s.taskPolicy.runFilter+` RETURNING id, source`, s.nowRFC3339(), s.nowUTC().Add(-24*time.Hour).Format(time.RFC3339))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, source string
		if err := rows.Scan(&id, &source); err != nil {
			return nil, nil, err
		}
		if source != "adhoc" && source != "test" {
			unknown = append(unknown, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = tx.Query(`SELECT id FROM task_runs WHERE status='queued'` + s.taskPolicy.runFilter + ` ORDER BY created_at, id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, nil, err
		}
		queued = append(queued, id)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return queued, unknown, tx.Commit()
}

// StartQueuedRun 在下发前原子认领尚未取消的运行。
func (s *MetaStore) StartQueuedRun(id string, at time.Time) (bool, error) {
	query := `UPDATE task_runs SET status='running', started_at=?
		WHERE id=? AND status='queued' AND cancel_requested=0` + s.taskPolicy.runFilter
	res, err := s.db.Exec(query, at.UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SQL 触发器使用 RAISE(IGNORE) 时也会返回 nil。零行更新不构成完成回执。
func requireOneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

// FinishTaskRun 原子完成执行记录。状态已被其他路径推进时不再覆写。
func (s *MetaStore) FinishTaskRun(id string, from, status model.RunStatus, end time.Time, message string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireOneRow(tx.Exec(`UPDATE task_runs SET status=?, ended_at=?, error=? WHERE id=? AND status=?`+s.taskPolicy.runFilter,
		status, end.UTC().Format(time.RFC3339Nano), message, id, from)); err != nil {
		return err
	}
	return tx.Commit()
}
