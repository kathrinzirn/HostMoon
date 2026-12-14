package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

// --- Runs, StepAttempts ---

func (s *MetaStore) CreateTaskRun(r *model.TaskRun) error {
	if !model.AutomationEnabled() && !IsImmediateRun(r) {
		return ErrNotFound
	}
	return s.insertTaskRun(s.db, r)
}

func (s *MetaStore) insertTaskRun(ex sqlExecer, r *model.TaskRun) error {
	if r.ID == "" {
		r.ID = "run_" + randHex(8)
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.nowUTC()
	}
	var schedStr any
	if r.ScheduledFor != nil {
		schedStr = r.ScheduledFor.UTC().Format(time.RFC3339)
	}
	err := requireOneRow(ex.Exec(`INSERT INTO task_runs(id, task_id, task_revision, name, source, actor, status, snapshot_json, idempotency_key, scheduled_for, cancel_requested, error, created_at`+s.taskPolicy.column+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', ?`+s.taskPolicy.value+`)`,
		r.ID, r.TaskID, r.TaskRevision, r.Name, r.Source, r.Actor, string(r.Status), sanitizeRunSnapshotJSON(r.Source, r.SnapshotJSON), r.IdempotencyKey, schedStr, r.CreatedAt.UTC().Format(time.RFC3339Nano),
	))
	if isUniqueConstraintErr(err) {
		return fmt.Errorf("%w: %v", ErrDuplicateRun, err)
	}
	return err
}

func (s *MetaStore) FindRunByIdempotencyKey(key string) (*model.TaskRun, error) {
	if key == "" {
		return nil, ErrNotFound
	}
	var id string
	err := s.ro().QueryRow(`SELECT id FROM task_runs WHERE idempotency_key = ? AND idempotency_key != '' LIMIT 1`, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.GetTaskRun(id)
}

func (s *MetaStore) UpdateTaskRunStatus(runID string, status model.RunStatus, startedAt, endedAt *time.Time, errMsg string) error {
	var st, en any
	if startedAt != nil {
		st = startedAt.UTC().Format(time.RFC3339Nano)
	}
	if endedAt != nil {
		en = endedAt.UTC().Format(time.RFC3339Nano)
	}
	return requireOneRow(s.db.Exec(`UPDATE task_runs SET status=?, started_at=COALESCE(?, started_at), ended_at=COALESCE(?, ended_at), error=CASE WHEN ?!='' THEN ? ELSE error END WHERE id=?`+s.taskPolicy.runFilter,
		string(status), st, en, errMsg, errMsg, runID))
}

// ResolveTaskRunStatus 用于对账或人工结案写回终态/未完成态，显式以最新 errMsg 覆盖旧错误（转 success 传空串即清空陈旧提示）。
func (s *MetaStore) ResolveTaskRunStatus(runID string, status model.RunStatus, endedAt *time.Time, errMsg string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var en any
	if endedAt != nil {
		en = endedAt.UTC().Format(time.RFC3339Nano)
	}
	err = requireOneRow(tx.Exec(`UPDATE task_runs SET status=?, ended_at=COALESCE(?, ended_at), error=? WHERE id=?`+s.taskPolicy.runFilter,
		string(status), en, errMsg, runID))
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ManualResolveTaskRun 在单一 SQLite 事务内原子更新所有待处理 step_attempts 与 task_runs 终态及原因，
// 任一表写入失败均整体回滚并返回错误，杜绝 Run 与 attempt 出现互相矛盾的状态。
func (s *MetaStore) ManualResolveTaskRun(runID string, targetStatus model.RunStatus, endedAt time.Time, note string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var affectedIDs []int64
	if rows, qerr := tx.Query(`SELECT id FROM step_attempts WHERE run_id=? AND status IN ('outcome_unknown', 'interrupted', 'link_lost', 'running') AND EXISTS (SELECT 1 FROM step_attempt_chunks c WHERE c.attempt_id = step_attempts.id) ORDER BY id ASC`, runID); qerr == nil {
		for rows.Next() {
			var aid int64
			if rows.Scan(&aid) == nil {
				affectedIDs = append(affectedIDs, aid)
			}
		}
		_ = rows.Close()
	}
	for _, aid := range affectedIDs {
		maxOut := s.getAttemptStreamMaxBytes(aid, "stdout")
		maxErr := s.getAttemptStreamMaxBytes(aid, "stderr")
		if _, err := compactAttemptBothStreamsTx(tx, aid, maxOut, maxErr); err != nil {
			return err
		}
	}

	enStr := endedAt.UTC().Format(time.RFC3339Nano)
	if _, err := tx.Exec(`UPDATE step_attempts SET status=?, ended_at=COALESCE(ended_at, ?) WHERE run_id=? AND status IN ('outcome_unknown', 'interrupted', 'link_lost', 'running')`,
		string(targetStatus), enStr, runID); err != nil {
		return err
	}
	if err := requireOneRow(tx.Exec(`UPDATE task_runs SET status=?, ended_at=COALESCE(ended_at, ?), error=? WHERE id=?`+s.taskPolicy.runFilter,
		string(targetStatus), enStr, note, runID)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, aid := range affectedIDs {
		s.clearAttemptChunkState(aid, "")
	}
	return nil
}

func (s *MetaStore) RequestCancelRun(runID string) error {
	return requireOneRow(s.db.Exec(`UPDATE task_runs SET cancel_requested = 1 WHERE id = ?`+s.taskPolicy.runFilter, runID))
}

func (s *MetaStore) GetTaskRun(runID string) (*model.TaskRun, error) {
	var r model.TaskRun
	var status, createdStr string
	var schedStr, startStr, endStr sql.NullString
	var cancelReq int
	err := s.ro().QueryRow(`SELECT id, task_id, task_revision, name, source, actor, status, snapshot_json, idempotency_key, scheduled_for, cancel_requested, error, created_at, started_at, ended_at`+s.taskPolicy.column+` FROM task_runs WHERE id = ?`+s.taskPolicy.runFilter, runID).
		Scan(&r.ID, &r.TaskID, &r.TaskRevision, &r.Name, &r.Source, &r.Actor, &status, &r.SnapshotJSON, &r.IdempotencyKey, &schedStr, &cancelReq, &r.Error, &createdStr, &startStr, &endStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.Status = model.RunStatus(status)
	r.CancelRequested = cancelReq == 1
	r.CreatedAt = parseTime(createdStr)
	if schedStr.Valid && schedStr.String != "" {
		t := parseTime(schedStr.String)
		r.ScheduledFor = &t
	}
	if startStr.Valid && startStr.String != "" {
		t := parseTime(startStr.String)
		r.StartedAt = &t
	}
	if endStr.Valid && endStr.String != "" {
		t := parseTime(endStr.String)
		r.EndedAt = &t
	}
	r.Attempts, err = s.ListStepAttempts(runID)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *MetaStore) ListTaskRuns(taskID, hostID, status string, limit int) ([]model.TaskRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT r.id, r.task_id, r.task_revision, r.name, r.source, r.actor, r.status, r.idempotency_key, r.scheduled_for, r.cancel_requested, r.error, r.created_at, r.started_at, r.ended_at
		FROM task_runs r WHERE 1=1` + s.taskPolicy.runFilter
	var args []any
	if taskID != "" {
		q += ` AND r.task_id = ?`
		args = append(args, taskID)
	}
	if hostID != "" {
		q += ` AND EXISTS (SELECT 1 FROM step_attempts a WHERE a.run_id = r.id AND a.host_id = ?)`
		args = append(args, hostID)
	}
	if status != "" {
		q += ` AND r.status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY r.created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.ro().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTaskRunRows(rows), nil
}

// ListTaskRunsByStatuses 单条 SQL 批量查询多个状态的近期运行记录，命中 idx_runs_status_created(status, created_at DESC)。
func (s *MetaStore) ListTaskRunsByStatuses(statuses []string, since time.Time, limit int) ([]model.TaskRun, error) {
	if len(statuses) == 0 {
		return []model.TaskRun{}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var qb strings.Builder
	qb.WriteString(`SELECT r.id, r.task_id, r.task_revision, r.name, r.source, r.actor, r.status, r.idempotency_key, r.scheduled_for, r.cancel_requested, r.error, r.created_at, r.started_at, r.ended_at
		FROM task_runs r WHERE r.status IN (`)
	args := make([]any, 0, len(statuses)+2)
	for i, st := range statuses {
		if i > 0 {
			qb.WriteByte(',')
		}
		qb.WriteByte('?')
		args = append(args, st)
	}
	qb.WriteByte(')')
	qb.WriteString(s.taskPolicy.runFilter)
	if !since.IsZero() {
		// 提前 1 秒规避 RFC3339('.') < ('Z') 亚秒级字典序边界，调用方按精确 CreatedAt 复核。
		qb.WriteString(` AND r.created_at >= ?`)
		args = append(args, since.UTC().Add(-time.Second).Format(time.RFC3339))
	}
	qb.WriteString(` ORDER BY r.created_at DESC LIMIT ?`)
	args = append(args, limit)
	rows, err := s.ro().Query(qb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTaskRunRows(rows), nil
}

func scanTaskRunRows(rows *sql.Rows) []model.TaskRun {
	out := []model.TaskRun{}
	for rows.Next() {
		var r model.TaskRun
		var st, ca string
		var sc, sa, ea sql.NullString
		var cr int
		if rows.Scan(&r.ID, &r.TaskID, &r.TaskRevision, &r.Name, &r.Source, &r.Actor, &st, &r.IdempotencyKey, &sc, &cr, &r.Error, &ca, &sa, &ea) == nil {
			r.Status = model.RunStatus(st)
			r.CancelRequested = cr == 1
			r.CreatedAt = parseTime(ca)
			if sc.Valid && sc.String != "" {
				t := parseTime(sc.String)
				r.ScheduledFor = &t
			}
			if sa.Valid && sa.String != "" {
				t := parseTime(sa.String)
				r.StartedAt = &t
			}
			if ea.Valid && ea.String != "" {
				t := parseTime(ea.String)
				r.EndedAt = &t
			}
			out = append(out, r)
		}
	}
	return out
}

// 传输可能只有源主机写入执行记录，目标与中继仍须参与鉴权。列表和时间线
// 都先选定 run_snapshots(id, snapshot_json)，再从同一份快照提取授权范围。
const runHostsCTE = `
	run_steps AS (
		SELECT r.id AS run_id, s.value AS step FROM run_snapshots r,
			json_each(CASE WHEN json_valid(r.snapshot_json) THEN r.snapshot_json END, '$.steps') s
		WHERE s.type='object'
	), run_hosts(run_id, host_id) AS (
		SELECT a.run_id, a.host_id FROM run_snapshots r JOIN step_attempts a ON a.run_id=r.id
		UNION ALL SELECT run_id, trim(h.value) FROM run_steps, json_each(step, '$.host_ids') h
		UNION ALL SELECT run_id, trim(json_extract(step, '$.source_host_id')) FROM run_steps
		UNION ALL SELECT run_id, trim(json_extract(step, '$.destination_host_id')) FROM run_steps
		UNION ALL SELECT run_id, trim(json_extract(step, '$.relay_host_id')) FROM run_steps
	)`

// ListRunHostIDs 批量查询已有执行记录的运行涉及的全部主机，尚未开始的运行由调用方单独核对。
func (s *MetaStore) ListRunHostIDs(ctx context.Context, runIDs []string) (map[string][]string, error) {
	out := make(map[string][]string, len(runIDs))
	if len(runIDs) == 0 {
		return out, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// 去重并过滤空串
	uniq := make([]string, 0, len(runIDs))
	seenID := make(map[string]struct{}, len(runIDs))
	for _, id := range runIDs {
		if id == "" {
			continue
		}
		if _, ok := seenID[id]; ok {
			continue
		}
		seenID[id] = struct{}{}
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return out, nil
	}
	const chunkSize = 400
	for start := 0; start < len(uniq); start += chunkSize {
		end := start + chunkSize
		if end > len(uniq) {
			end = len(uniq)
		}
		chunk := uniq[start:end]
		var qb strings.Builder
		qb.WriteString(`WITH run_snapshots AS (SELECT id, snapshot_json FROM task_runs WHERE id IN (`)
		args := make([]any, len(chunk))
		for i, id := range chunk {
			if i > 0 {
				qb.WriteByte(',')
			}
			qb.WriteByte('?')
			args[i] = id
		}
		qb.WriteString(`) AND EXISTS (SELECT 1 FROM step_attempts a WHERE a.run_id=task_runs.id AND a.host_id!='')` +
			s.taskPolicy.runFilter + `), ` + runHostsCTE + `
			SELECT DISTINCT run_id, host_id FROM run_hosts WHERE host_id!='' ORDER BY run_id, host_id`)
		rows, err := s.ro().QueryContext(ctx, qb.String(), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rid, hid string
			if err := rows.Scan(&rid, &hid); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[rid] = append(out[rid], hid)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func (s *MetaStore) CreateStepAttempt(a *model.StepAttempt) (int64, error) {
	if a.StartedAt.IsZero() {
		a.StartedAt = s.nowUTC()
	}
	res, err := s.db.Exec(`INSERT INTO step_attempts(run_id, step_index, step_name, host_id, host_name, attempt, status, progress_json, started_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.RunID, a.StepIndex, a.StepName, a.HostID, a.HostName, a.AttemptNum, string(a.Status), a.ProgressJSON, a.StartedAt.UTC().Format(time.RFC3339Nano))
	if err := requireOneRow(res, err); err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	a.ID = id
	return id, nil
}

const defaultAttemptMaxBytes = 512 * 1024

func normalizeAttemptStream(stream string) string {
	if stream == "stderr" {
		return "stderr"
	}
	return "stdout"
}

func (s *MetaStore) attemptLock(attemptID int64) *sync.Mutex {
	return &s.attemptLocks[uint64(attemptID)%uint64(len(s.attemptLocks))]
}

func (s *MetaStore) getAttemptStreamState(attemptID int64, stream string) *attemptStreamState {
	s.attemptChunkMu.Lock()
	defer s.attemptChunkMu.Unlock()
	if s.attemptChunks == nil {
		return nil
	}
	st := s.attemptChunks[attemptStreamKey{attemptID: attemptID, stream: stream}]
	if st == nil {
		return nil
	}
	cp := *st
	return &cp
}

func (s *MetaStore) setAttemptStreamState(attemptID int64, stream string, st attemptStreamState) {
	s.attemptChunkMu.Lock()
	if s.attemptChunks == nil {
		s.attemptChunks = make(map[attemptStreamKey]*attemptStreamState)
	}
	cp := st
	s.attemptChunks[attemptStreamKey{attemptID: attemptID, stream: stream}] = &cp
	s.attemptChunkMu.Unlock()
}

func (s *MetaStore) getAttemptStreamMaxBytes(attemptID int64, stream string) int {
	s.attemptChunkMu.Lock()
	defer s.attemptChunkMu.Unlock()
	if st := s.attemptChunks[attemptStreamKey{attemptID: attemptID, stream: stream}]; st != nil && st.maxBytes > 0 {
		return st.maxBytes
	}
	return defaultAttemptMaxBytes
}

func (s *MetaStore) clearAttemptChunkState(attemptID int64, stream string) {
	s.attemptChunkMu.Lock()
	if s.attemptChunks != nil {
		if stream == "" {
			delete(s.attemptChunks, attemptStreamKey{attemptID: attemptID, stream: "stdout"})
			delete(s.attemptChunks, attemptStreamKey{attemptID: attemptID, stream: "stderr"})
		} else {
			delete(s.attemptChunks, attemptStreamKey{attemptID: attemptID, stream: stream})
		}
	}
	s.attemptChunkMu.Unlock()
}

func tailTruncateBytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = defaultAttemptMaxBytes
	}
	if len(s) <= maxBytes {
		return s, false
	}
	return s[len(s)-maxBytes:], true
}

func compactAttemptStreamTx(tx *sql.Tx, attemptID int64, col string, maxBytes int) (int, bool, error) {
	var hasChunks int
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM step_attempt_chunks WHERE attempt_id = ? AND stream = ?)`, attemptID, col).Scan(&hasChunks); err != nil {
		return 0, false, err
	}
	var base string
	var curTrunc int
	if err := tx.QueryRow(`SELECT `+col+`, truncated FROM step_attempts WHERE id = ?`, attemptID).Scan(&base, &curTrunc); err != nil {
		return 0, false, err
	}
	if hasChunks == 0 {
		kept, trunc := tailTruncateBytes(base, maxBytes)
		if trunc {
			if _, err := tx.Exec(`UPDATE step_attempts SET `+col+` = ?, truncated = 1 WHERE id = ?`, kept, attemptID); err != nil {
				return 0, false, err
			}
		}
		return len(kept), trunc || curTrunc == 1, nil
	}
	rows, err := tx.Query(`SELECT data FROM step_attempt_chunks WHERE attempt_id = ? AND stream = ? ORDER BY seq ASC`, attemptID, col)
	if err != nil {
		return 0, false, err
	}
	var sb strings.Builder
	sb.WriteString(base)
	for rows.Next() {
		var part string
		if err := rows.Scan(&part); err != nil {
			_ = rows.Close()
			return 0, false, err
		}
		sb.WriteString(part)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, false, err
	}
	_ = rows.Close()

	kept, trunc := tailTruncateBytes(sb.String(), maxBytes)
	truncFlag := 0
	if trunc || curTrunc == 1 {
		truncFlag = 1
	}
	if _, err := tx.Exec(`UPDATE step_attempts SET `+col+` = ?, truncated = CASE WHEN ? = 1 THEN 1 ELSE truncated END WHERE id = ?`,
		kept, truncFlag, attemptID); err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec(`DELETE FROM step_attempt_chunks WHERE attempt_id = ? AND stream = ?`, attemptID, col); err != nil {
		return 0, false, err
	}
	return len(kept), truncFlag == 1, nil
}

func compactAttemptBothStreamsTx(tx *sql.Tx, attemptID int64, maxOut, maxErr int) (bool, error) {
	var hasAny int
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM step_attempt_chunks WHERE attempt_id = ?)`, attemptID).Scan(&hasAny); err != nil || hasAny == 0 {
		return false, err
	}
	_, trOut, err := compactAttemptStreamTx(tx, attemptID, "stdout", maxOut)
	if err != nil {
		return false, err
	}
	_, trErr, err := compactAttemptStreamTx(tx, attemptID, "stderr", maxErr)
	if err != nil {
		return false, err
	}
	return trOut || trErr, nil
}

func (s *MetaStore) AppendAttemptOutput(attemptID int64, stream, chunk string, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = defaultAttemptMaxBytes
	}
	col := normalizeAttemptStream(stream)
	lock := s.attemptLock(attemptID)
	lock.Lock()
	defer lock.Unlock()

	st := s.getAttemptStreamState(attemptID, col)
	if st == nil {
		var baseBytes, curTrunc int
		if err := s.db.QueryRow(`SELECT LENGTH(CAST(`+col+` AS BLOB)), truncated FROM step_attempts WHERE id = ?`, attemptID).Scan(&baseBytes, &curTrunc); err != nil {
			return err
		}
		var maxSeq int64
		var chunkBytes, chunkCnt int
		if err := s.db.QueryRow(`SELECT COALESCE(MAX(seq), 0), COALESCE(SUM(LENGTH(CAST(data AS BLOB))), 0), COUNT(1) FROM step_attempt_chunks WHERE attempt_id = ? AND stream = ?`,
			attemptID, col).Scan(&maxSeq, &chunkBytes, &chunkCnt); err != nil {
			return err
		}
		st = &attemptStreamState{
			maxBytes:    maxBytes,
			approxBytes: baseBytes + chunkBytes,
			nextSeq:     maxSeq,
			chunkCount:  chunkCnt,
			truncated:   curTrunc == 1,
		}
	}

	// 单片即超限时直接截尾落盘并清空历史分片，避免超大文本写入放大
	if len(chunk) > maxBytes {
		tail := chunk[len(chunk)-maxBytes:]
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(`UPDATE step_attempts SET `+col+` = ?, truncated = 1 WHERE id = ?`, tail, attemptID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM step_attempt_chunks WHERE attempt_id = ? AND stream = ?`, attemptID, col); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		s.setAttemptStreamState(attemptID, col, attemptStreamState{
			maxBytes:    maxBytes,
			approxBytes: len(tail),
			nextSeq:     0,
			chunkCount:  0,
			truncated:   true,
		})
		return nil
	}

	st.maxBytes = maxBytes
	nextApprox := st.approxBytes + len(chunk)
	overLimit := nextApprox > maxBytes
	if len(chunk) == 0 && !overLimit {
		s.setAttemptStreamState(attemptID, col, *st)
		return nil
	}
	nextSeq := st.nextSeq + 1
	nextCnt := st.chunkCount + 1
	needCompact := overLimit && (nextApprox >= maxBytes*2 || nextCnt >= 256)

	if !needCompact {
		if overLimit && !st.truncated {
			tx, err := s.db.Begin()
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback() }()
			if len(chunk) > 0 {
				if _, err := tx.Exec(`INSERT INTO step_attempt_chunks(attempt_id, stream, seq, data) VALUES (?, ?, ?, ?)`, attemptID, col, nextSeq, chunk); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`UPDATE step_attempts SET truncated = 1 WHERE id = ?`, attemptID); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			st.truncated = true
		} else if len(chunk) > 0 {
			if _, err := s.db.Exec(`INSERT INTO step_attempt_chunks(attempt_id, stream, seq, data) VALUES (?, ?, ?, ?)`, attemptID, col, nextSeq, chunk); err != nil {
				return err
			}
		}
		if len(chunk) > 0 {
			st.nextSeq = nextSeq
			st.approxBytes = nextApprox
			st.chunkCount = nextCnt
		}
		s.setAttemptStreamState(attemptID, col, *st)
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if len(chunk) > 0 {
		if _, err := tx.Exec(`INSERT INTO step_attempt_chunks(attempt_id, stream, seq, data) VALUES (?, ?, ?, ?)`, attemptID, col, nextSeq, chunk); err != nil {
			return err
		}
	}
	keptLen, trunc, err := compactAttemptStreamTx(tx, attemptID, col, maxBytes)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.setAttemptStreamState(attemptID, col, attemptStreamState{
		maxBytes:    maxBytes,
		approxBytes: keptLen,
		nextSeq:     0,
		chunkCount:  0,
		truncated:   st.truncated || trunc,
	})
	return nil
}

func (s *MetaStore) SetAttemptStdout(attemptID int64, stdout string) error {
	lock := s.attemptLock(attemptID)
	lock.Lock()
	defer lock.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE step_attempts SET stdout = ? WHERE id = ?`, stdout, attemptID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM step_attempt_chunks WHERE attempt_id = ? AND stream = 'stdout'`, attemptID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.clearAttemptChunkState(attemptID, "stdout")
	return nil
}

// UpdateStepAttemptProgress 实时写入大文件流式传输的进度 JSON（W-12，仅对仍处于 running 的 attempt 生效，防迟到进度帧覆写终态）。
func (s *MetaStore) UpdateStepAttemptProgress(attemptID int64, progressJSON string) error {
	_, err := s.UpdateStepAttemptProgressIfRunning(attemptID, progressJSON)
	return err
}

// UpdateStepAttemptProgressIfRunning 仅在 attempt 仍处于 running 时写入流式进度 JSON 并返回是否实际更新，
// 供网关据此决定是否向外广播进度事件，杜绝迟到 streaming 帧覆盖 committed/100% 终态或广播倒退进度。
func (s *MetaStore) UpdateStepAttemptProgressIfRunning(attemptID int64, progressJSON string) (bool, error) {
	res, err := s.db.Exec(`UPDATE step_attempts SET progress_json = ? WHERE id = ? AND status = ?`,
		progressJSON, attemptID, string(model.RunRunning))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *MetaStore) FinishStepAttempt(attemptID int64, status model.RunStatus, exitCode *int, timedOut, truncated bool, receipt string) error {
	lock := s.attemptLock(attemptID)
	lock.Lock()
	defer lock.Unlock()
	to, tr := 0, 0
	if timedOut {
		to = 1
	}
	if truncated {
		tr = 1
	}
	maxOut := s.getAttemptStreamMaxBytes(attemptID, "stdout")
	maxErr := s.getAttemptStreamMaxBytes(attemptID, "stderr")
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	compTrunc, err := compactAttemptBothStreamsTx(tx, attemptID, maxOut, maxErr)
	if err != nil {
		return err
	}
	if compTrunc {
		tr = 1
	}
	if err := requireOneRow(tx.Exec(`UPDATE step_attempts SET status=?, exit_code=?, timed_out=?, truncated=CASE WHEN ?=1 THEN 1 ELSE truncated END, transfer_receipt=CASE WHEN ?!='' THEN ? ELSE transfer_receipt END, ended_at=? WHERE id=?`,
		string(status), exitCode, to, tr, receipt, receipt, s.nowRFC3339(), attemptID)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.clearAttemptChunkState(attemptID, "")
	return nil
}

// FinalizeTransferAttemptSuccess 用单条原子 UPDATE 一并落盘传输最终进度、stdout、回执与 attempt 终态，
// 杜绝 progress_json 写失败却落盘 attempt=success 的分裂状态，并向上传播数据库写入错误；
// 若目标 attempt 不存在或已被历史清理删除（RowsAffected == 0），返回 ErrNotFound 阻止网关封口或广播虚假 committed。
func (s *MetaStore) FinalizeTransferAttemptSuccess(attemptID int64, doneProgJSON, receiptJSON string) error {
	lock := s.attemptLock(attemptID)
	lock.Lock()
	defer lock.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE step_attempts SET stdout=?, progress_json=?, status=?, exit_code=0, timed_out=0, transfer_receipt=?, ended_at=? WHERE id=?`,
		doneProgJSON, doneProgJSON, string(model.RunSuccess), receiptJSON, s.nowRFC3339(), attemptID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM step_attempt_chunks WHERE attempt_id = ?`, attemptID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.clearAttemptChunkState(attemptID, "")
	return nil
}

func (s *MetaStore) ListStepAttempts(runID string) ([]model.StepAttempt, error) {
	tx, err := s.ro().Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query(`SELECT id, run_id, step_index, step_name, host_id, host_name, attempt, status, exit_code, timed_out, stdout, stderr, truncated, transfer_receipt, progress_json, started_at, ended_at
		FROM step_attempts WHERE run_id = ? ORDER BY step_index, id`, runID)
	if err != nil {
		return nil, err
	}
	out := []model.StepAttempt{}
	idxByID := make(map[int64]int)
	for rows.Next() {
		var a model.StepAttempt
		var st, sa string
		var ea sql.NullString
		var ec sql.NullInt64
		var to, tr int
		if err := rows.Scan(&a.ID, &a.RunID, &a.StepIndex, &a.StepName, &a.HostID, &a.HostName, &a.AttemptNum, &st, &ec, &to, &a.Stdout, &a.Stderr, &tr, &a.TransferReceipt, &a.ProgressJSON, &sa, &ea); err != nil {
			rows.Close()
			return nil, err
		}
		a.Status = model.RunStatus(st)
		if ec.Valid {
			v := int(ec.Int64)
			a.ExitCode = &v
		}
		a.TimedOut = to == 1
		a.Truncated = tr == 1
		a.StartedAt = parseTime(sa)
		if ea.Valid && ea.String != "" {
			t := parseTime(ea.String)
			a.EndedAt = &t
		}
		idxByID[a.ID] = len(out)
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}

	const chunkQueryBatch = 400
	var outBuilders map[int]*strings.Builder
	var errBuilders map[int]*strings.Builder
	for start := 0; start < len(out); start += chunkQueryBatch {
		end := start + chunkQueryBatch
		if end > len(out) {
			end = len(out)
		}
		slice := out[start:end]
		args := make([]any, len(slice))
		for i, a := range slice {
			args[i] = a.ID
		}
		q := `SELECT attempt_id, stream, data FROM step_attempt_chunks WHERE attempt_id IN (?` + strings.Repeat(`,?`, len(slice)-1) + `) ORDER BY attempt_id ASC, stream ASC, seq ASC`
		crows, cerr := tx.Query(q, args...)
		if cerr != nil {
			return nil, cerr
		}
		for crows.Next() {
			var aid int64
			var stream, data string
			if err := crows.Scan(&aid, &stream, &data); err != nil {
				crows.Close()
				return nil, err
			}
			pos, ok := idxByID[aid]
			if !ok {
				continue
			}
			if stream == "stderr" {
				if errBuilders == nil {
					errBuilders = make(map[int]*strings.Builder)
				}
				b := errBuilders[pos]
				if b == nil {
					b = &strings.Builder{}
					b.WriteString(out[pos].Stderr)
					errBuilders[pos] = b
				}
				b.WriteString(data)
			} else {
				if outBuilders == nil {
					outBuilders = make(map[int]*strings.Builder)
				}
				b := outBuilders[pos]
				if b == nil {
					b = &strings.Builder{}
					b.WriteString(out[pos].Stdout)
					outBuilders[pos] = b
				}
				b.WriteString(data)
			}
		}
		if err := crows.Err(); err != nil {
			return nil, err
		}
		if err := crows.Close(); err != nil {
			return nil, err
		}
	}
	for pos, b := range outBuilders {
		kept, trunc := tailTruncateBytes(b.String(), s.getAttemptStreamMaxBytes(out[pos].ID, "stdout"))
		out[pos].Stdout = kept
		if trunc {
			out[pos].Truncated = true
		}
	}
	for pos, b := range errBuilders {
		kept, trunc := tailTruncateBytes(b.String(), s.getAttemptStreamMaxBytes(out[pos].ID, "stderr"))
		out[pos].Stderr = kept
		if trunc {
			out[pos].Truncated = true
		}
	}
	return out, nil
}

// --- Alerts, Channels, Outbox ---

// 即使请求提供了一个旧规则的 ID，也只能修改本构建可见的规则。
func alertRuleFilter() string {
	return alertKindFilter("kind")
}

func (s *MetaStore) SaveAlertRule(r *model.AlertRule) error {
	if !r.Kind.Available() {
		return errors.New("当前构建未启用此告警规则")
	}
	now := s.nowUTC()
	if r.ID == "" {
		r.ID = "rule_" + randHex(8)
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	en := 0
	if r.Enabled {
		en = 1
	}
	err = requireOneRow(s.db.Exec(`INSERT INTO alert_rules(id, name, kind, enabled, data_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, kind=excluded.kind, enabled=excluded.enabled, data_json=excluded.data_json, updated_at=excluded.updated_at
		WHERE 1=1`+alertRuleFilter(),
		r.ID, r.Name, string(r.Kind), en, string(b), r.CreatedAt.Format(time.RFC3339), r.UpdatedAt.Format(time.RFC3339)))
	if err == nil {
		s.invalidateAlertRulesCache()
	}
	return err
}

func (s *MetaStore) invalidateAlertRulesCache() {
	s.cacheMu.Lock()
	s.alertRulesLoaded = false
	s.alertRulesCached = nil
	s.cacheMu.Unlock()
}

func cloneAlertRule(r model.AlertRule) model.AlertRule {
	r.ScopeHostIDs = cloneStringSlice(r.ScopeHostIDs)
	r.ScopeFolderIDs = cloneStringSlice(r.ScopeFolderIDs)
	r.ScopeTags = cloneStringSlice(r.ScopeTags)
	r.ExcludeHosts = cloneStringSlice(r.ExcludeHosts)
	r.ChannelIDs = cloneStringSlice(r.ChannelIDs)
	if r.NotifyRecovery != nil {
		v := *r.NotifyRecovery
		r.NotifyRecovery = &v
	}
	if r.SilencedUntil != nil {
		t := *r.SilencedUntil
		r.SilencedUntil = &t
	}
	return r
}

func (s *MetaStore) ListAlertRules() ([]model.AlertRule, error) {
	s.cacheMu.RLock()
	if s.alertRulesLoaded {
		cached := s.alertRulesCached
		s.cacheMu.RUnlock()
		out := make([]model.AlertRule, len(cached))
		for i := range cached {
			out[i] = cloneAlertRule(cached[i])
		}
		return out, nil
	}
	s.cacheMu.RUnlock()

	rows, err := s.ro().Query(`SELECT data_json FROM alert_rules WHERE 1=1` + alertRuleFilter() + ` ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AlertRule{}
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) == nil {
			var r model.AlertRule
			if json.Unmarshal([]byte(raw), &r) == nil && r.Kind.Available() {
				// hm:if network
				projectNetworkAlertRule(&r)
				// hm:end
				out = append(out, r)
			}
		}
	}
	s.cacheMu.Lock()
	s.alertRulesLoaded = true
	s.alertRulesCached = out
	s.cacheMu.Unlock()

	cp := make([]model.AlertRule, len(out))
	for i := range out {
		cp[i] = cloneAlertRule(out[i])
	}
	return cp, nil
}

func (s *MetaStore) DeleteAlertRule(id string) error {
	filter := alertRuleFilter()
	result, err := s.db.Exec(`DELETE FROM alert_rules WHERE id = ?`+filter, id)
	if filter != "" {
		err = requireOneRow(result, err)
	}
	if err == nil {
		s.invalidateAlertRulesCache()
	}
	return err
}

// SaveIncident 保存告警事件；更新冲突时绝不覆写 ack_by / ack_at（P0-9）。
func (s *MetaStore) SaveIncident(inc *model.AlertIncident) error {
	return saveIncident(s.db, inc)
}

func saveIncident(ex sqlExecer, inc *model.AlertIncident) error {
	if !inc.RuleKind.Available() {
		return errors.New("当前构建未启用此告警规则")
	}
	var ackAt, resAt any
	if inc.AckAt != nil {
		ackAt = inc.AckAt.UTC().Format(time.RFC3339)
	}
	if inc.ResolvedAt != nil {
		resAt = inc.ResolvedAt.UTC().Format(time.RFC3339)
	}
	values := []any{
		inc.ID, inc.RuleID, inc.RuleName, string(inc.RuleKind), inc.HostID, inc.HostName, inc.TargetRef, inc.Severity,
		inc.State, inc.Version, inc.Value, inc.Summary, inc.ContextJSON, inc.CausationID, inc.AckBy, ackAt,
		inc.StartedAt.UTC().Format(time.RFC3339), inc.LastEvalAt.UTC().Format(time.RFC3339Nano), resAt,
	}
	guard, updateGuard := "", ""
	return requireOneRow(ex.Exec(`INSERT INTO alert_incidents(
			id, rule_id, rule_name, rule_kind, host_id, host_name, target_ref, severity, state, version,
			value, summary, context_json, causation_id, ack_by, ack_at, started_at, last_eval_at, resolved_at
		) SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?`+guard+`
		ON CONFLICT(id) DO UPDATE SET state=excluded.state, version=excluded.version, value=excluded.value,
			summary=excluded.summary, context_json=excluded.context_json,
			last_eval_at=excluded.last_eval_at, resolved_at=excluded.resolved_at`+updateGuard, values...))
}

// GetIncident 按 ID 精确查询单条告警事件（供领域层 AckIncident 严格单条鉴权，P0-F）。
func (s *MetaStore) GetIncident(id string) (*model.AlertIncident, error) {
	row := s.ro().QueryRow(`SELECT `+incidentColumns+`
		FROM alert_incidents WHERE id = ?`+incidentFilter(), id)
	return scanIncidentRow(row)
}

func (s *MetaStore) ListIncidents(state string, limit int) ([]model.AlertIncident, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return s.listIncidents(state, limit)
}

// FiringIncidents restores the full active set on startup, regardless of page size in the REST API.
func (s *MetaStore) FiringIncidents() ([]model.AlertIncident, error) {
	return s.listIncidents(model.IncidentStateFiring, -1)
}
func (s *MetaStore) listIncidents(state string, limit int) ([]model.AlertIncident, error) {
	q := `SELECT ` + incidentColumns + ` FROM alert_incidents WHERE 1=1` + incidentFilter()
	var args []any
	if state != "" {
		q += ` AND state = ?`
		args = append(args, state)
	}
	q += ` ORDER BY started_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.ro().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AlertIncident{}
	for rows.Next() {
		if inc, err := scanIncidentRow(rows); err == nil {
			out = append(out, *inc)
		}
	}
	return out, nil
}

func scanIncidentRow(sc rowScanner) (*model.AlertIncident, error) {
	var inc model.AlertIncident
	var rk, sa, le string
	var aa, ra sql.NullString
	err := sc.Scan(&inc.ID, &inc.RuleID, &inc.RuleName, &rk, &inc.HostID, &inc.HostName, &inc.TargetRef, &inc.Severity, &inc.State, &inc.Version, &inc.Value, &inc.Summary, &inc.ContextJSON, &inc.CausationID, &inc.AckBy, &aa, &sa, &le, &ra)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	inc.RuleKind = model.AlertRuleKind(rk)
	inc.StartedAt = parseTime(sa)
	inc.LastEvalAt = parseTime(le)
	if aa.Valid && aa.String != "" {
		t := parseTime(aa.String)
		inc.AckAt = &t
	}
	if ra.Valid && ra.String != "" {
		t := parseTime(ra.String)
		inc.ResolvedAt = &t
	}
	return &inc, nil
}

func (s *MetaStore) AckIncident(id, actor string) error {
	now := s.nowRFC3339()
	return requireOneRow(s.db.Exec(`UPDATE alert_incidents SET ack_by=?, ack_at=? WHERE id=?`+incidentFilter(), actor, now, id))
}

// ResolveHostIncidents 将指定主机名下全部未结案告警（pending/firing）置为 resolved（O-15）。
func (s *MetaStore) ResolveHostIncidents(hostID, reason string) (int64, error) {
	return resolveHostIncidentsExec(s.db, hostID, reason, s.nowRFC3339())
}

// ResolveIncidentByID 按事件 ID 原子关闭仍处于 pending/firing 的单条告警（用于规则变更/禁用/删除及历史结案对账）。
func (s *MetaStore) ResolveIncidentByID(id, reason string, event *model.OutboxEvent) (bool, error) {
	if strings.TrimSpace(id) == "" {
		return false, nil
	}
	now := s.nowRFC3339()
	suffix := ""
	if strings.TrimSpace(reason) != "" {
		suffix = " [" + strings.TrimSpace(reason) + "]"
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE alert_incidents
		SET state = 'resolved', version = version + 1, last_eval_at = ?, resolved_at = ?, retirement_pending=?,
			summary = CASE WHEN ? != '' THEN summary || ? ELSE summary END
		WHERE id = ? AND state IN ('pending', 'firing')`+incidentFilter(),
		now, now, !extendedDeliveriesEnabled(), suffix, suffix, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if err = enqueueOutbox(tx, event, s.nowUTC(), 0); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func resolveHostIncidentsExec(ex sqlExecer, hostID, reason, now string) (int64, error) {
	if hostID == "" {
		return 0, nil
	}
	suffix := ""
	if strings.TrimSpace(reason) != "" {
		suffix = " [" + strings.TrimSpace(reason) + "]"
	}
	res, err := ex.Exec(`UPDATE alert_incidents
		SET state = 'resolved', version = version + 1, last_eval_at = ?, resolved_at = ?, retirement_pending=?,
			summary = CASE WHEN ? != '' THEN summary || ? ELSE summary END
		WHERE host_id = ? AND state IN ('pending', 'firing')`+incidentFilter(),
		now, now, !extendedDeliveriesEnabled(), suffix, suffix, hostID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// SaveAlertChannel 在同一事务读取并比对渠道类型、投递地址与凭据使用范围。
func (s *MetaStore) SaveAlertChannel(ch *model.AlertChannel) error {
	if ch.Kind != "telegram" && ch.Kind != model.WebhookChannelKind() {
		return errors.New("不支持的告警渠道类型")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.nowUTC()
	if ch.ID == "" {
		ch.ID = "ch_" + randHex(8)
	}

	var oldCfg map[string]any
	var oldKind, oldCfgRaw, oldCreated string
	err = tx.QueryRow(`SELECT kind, config_json, created_at FROM alert_channels WHERE id = ?`, ch.ID).Scan(&oldKind, &oldCfgRaw, &oldCreated)
	switch {
	case err == nil:
		oldCfg, err = s.decodeChannel(ch.ID, oldCfgRaw)
		if err != nil {
			return err
		}
		if parsed := parseTime(oldCreated); !parsed.IsZero() {
			ch.CreatedAt = parsed
		}
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if ch.CreatedAt.IsZero() {
		ch.CreatedAt = now
	}
	ch.UpdatedAt = now

	merged, err := mergeChannelConfig(ch, storedChannelKind(oldKind), oldCfg)
	if err != nil {
		return err
	}
	b, err := s.encodeChannel(ch.ID, merged)
	if err != nil {
		return err
	}
	en := 0
	if ch.Enabled {
		en = 1
	}
	if _, err := tx.Exec(`INSERT INTO alert_channels(id, name, kind, enabled, config_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, kind=excluded.kind, enabled=excluded.enabled, config_json=excluded.config_json, updated_at=excluded.updated_at`,
		ch.ID, ch.Name, ch.Kind, en, string(b), ch.CreatedAt.Format(time.RFC3339), ch.UpdatedAt.Format(time.RFC3339)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	ch.Config = channelConfigForBuild(merged)
	return nil
}

func (s *MetaStore) ListAlertChannels() ([]model.AlertChannel, error) {
	rows, err := s.ro().Query(`SELECT id, name, kind, enabled, config_json, created_at, updated_at FROM alert_channels ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AlertChannel{}
	for rows.Next() {
		var ch model.AlertChannel
		var en int
		var cfg, ca, ua string
		if rows.Scan(&ch.ID, &ch.Name, &ch.Kind, &en, &cfg, &ca, &ua) == nil {
			ch.Kind = storedChannelKind(ch.Kind)
			ch.Enabled = en == 1
			ch.Config, err = s.decodeChannel(ch.ID, cfg)
			if err != nil {
				return nil, err
			}
			ch.Config = channelConfigForBuild(ch.Config)
			ch.CreatedAt = parseTime(ca)
			ch.UpdatedAt = parseTime(ua)
			out = append(out, ch)
		}
	}
	return out, nil
}

func (s *MetaStore) DeleteAlertChannel(id string) error {
	_, err := s.db.Exec(`DELETE FROM alert_channels WHERE id = ?`, id)
	return err
}

// --- Outbox Events（持久化投递 + 崩溃恢复 + SSE 游标回放，P0-9） ---

func (s *MetaStore) EnqueueOutbox(ev *model.OutboxEvent) error {
	return enqueueOutbox(s.db, ev, s.nowUTC(), 0)
}

func enqueueOutbox(ex sqlExecer, ev *model.OutboxEvent, now time.Time, priority int) error {
	if ev == nil {
		return errors.New("nil outbox event")
	}
	if ev.ID == "" {
		ev.ID = "evt_" + randHex(8)
	}
	if ev.Status == "" {
		ev.Status = "pending"
	}
	if ev.NextTryAt.IsZero() {
		ev.NextTryAt = now
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = now
	}
	res, err := ex.Exec(`INSERT INTO outbox_events(id, topic, channel_id, payload_json, status, attempts, next_try_at, last_error, created_at, due_ms, priority)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.Topic, ev.ChannelID, ev.PayloadJSON, ev.Status, ev.Attempts,
		ev.NextTryAt.UTC().Format(time.RFC3339Nano), ev.LastError, ev.CreatedAt.UTC().Format(time.RFC3339Nano), ev.NextTryAt.UnixMilli(), priority)
	if err := requireOneRow(res, err); err != nil {
		return err
	}
	if seq, err := res.LastInsertId(); err == nil {
		ev.Seq = seq
	}
	return nil
}

func (s *MetaStore) ListDueOutbox(now time.Time, limit int) ([]model.OutboxEvent, error) {
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.ro().Query(`SELECT rowid, id, topic, channel_id, payload_json, status, attempts, next_try_at, last_error, created_at
		FROM outbox_events WHERE status IN ('pending','sending') AND due_ms <= ?`+outboxFilter("")+` ORDER BY priority DESC, due_ms, rowid LIMIT ?`, now.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.OutboxEvent{}
	for rows.Next() {
		ev, err := scanOutboxRow(rows)
		if err != nil {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

func (s *MetaStore) MarkOutboxDone(id string) error {
	_, err := s.db.Exec(`UPDATE outbox_events SET status = 'done', last_error = '' WHERE id = ?`, id)
	return err
}

func (s *MetaStore) MarkOutboxRetry(id string, nextTryAt time.Time, lastErr string, dead bool) error {
	status := "pending"
	if dead {
		status = "dead"
	}
	if nextTryAt.IsZero() {
		nextTryAt = s.nowUTC()
	}
	_, err := s.db.Exec(`UPDATE outbox_events SET status = ?, attempts = attempts + 1, next_try_at = ?, due_ms = ?, last_error = ? WHERE id = ?`,
		status, nextTryAt.UTC().Format(time.RFC3339Nano), nextTryAt.UnixMilli(), lastErr, id)
	return err
}

// ListOutboxSince 按单调插入序返回指定事件 ID 之后的出站事件，支撑 SSE Last-Event-ID 断线无损回放。
func (s *MetaStore) ListOutboxSince(afterEventID string, limit int) ([]model.OutboxEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var afterSeq int64
	if afterEventID != "" {
		err := s.ro().QueryRow(`SELECT rowid FROM outbox_events WHERE id = ?`, afterEventID).Scan(&afterSeq)
		if errors.Is(err, sql.ErrNoRows) {
			// 游标对应事件已被历史清理时，退化为返回最近 limit 条按时间正序排列
			rows, err := s.ro().Query(`SELECT rowid, id, topic, channel_id, payload_json, status, attempts, next_try_at, last_error, created_at
				FROM (SELECT rowid, id, topic, channel_id, payload_json, status, attempts, next_try_at, last_error, created_at
					FROM outbox_events WHERE 1=1`+outboxFilter("")+` ORDER BY rowid DESC LIMIT ?) ORDER BY rowid ASC`, limit)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			return collectOutboxRows(rows), nil
		}
		if err != nil {
			return nil, err
		}
	}
	rows, err := s.ro().Query(`SELECT rowid, id, topic, channel_id, payload_json, status, attempts, next_try_at, last_error, created_at
		FROM outbox_events WHERE rowid > ?`+outboxFilter("")+` ORDER BY rowid ASC LIMIT ?`, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectOutboxRows(rows), nil
}

func scanOutboxRow(rows *sql.Rows) (model.OutboxEvent, error) {
	var ev model.OutboxEvent
	var nextStr, createdStr string
	if err := rows.Scan(&ev.Seq, &ev.ID, &ev.Topic, &ev.ChannelID, &ev.PayloadJSON, &ev.Status, &ev.Attempts, &nextStr, &ev.LastError, &createdStr); err != nil {
		return model.OutboxEvent{}, err
	}
	ev.NextTryAt = parseTime(nextStr)
	ev.CreatedAt = parseTime(createdStr)
	return ev, nil
}

func collectOutboxRows(rows *sql.Rows) []model.OutboxEvent {
	out := []model.OutboxEvent{}
	for rows.Next() {
		if ev, err := scanOutboxRow(rows); err == nil {
			out = append(out, ev)
		}
	}
	return out
}

// --- API / MCP Tokens, ActionPlans & Audit ---

func (s *MetaStore) CreateAPIToken(name string, scope model.TokenScope, allowedTags, allowedHosts []string, ttlDays int) (plain string, tok *model.APIToken, err error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	plain = "hm_tok_" + hex.EncodeToString(raw)
	now := s.nowUTC()
	tok = &model.APIToken{
		ID:           "tok_" + randHex(6),
		Name:         name,
		Prefix:       plain[:14],
		Scope:        scope,
		AllowedTags:  allowedTags,
		AllowedHosts: allowedHosts,
		CreatedAt:    now,
	}
	var expStr any
	if ttlDays > 0 {
		exp := now.Add(time.Duration(ttlDays) * 24 * time.Hour)
		tok.ExpiresAt = &exp
		expStr = exp.Format(time.RFC3339)
	}
	b, _ := json.Marshal(tok)
	_, err = s.db.Exec(`INSERT INTO api_tokens(id, token_hash, name, prefix, scope, data_json, expires_at, revoked, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		tok.ID, SHA256Hex(plain), tok.Name, tok.Prefix, string(tok.Scope), string(b), expStr, now.Format(time.RFC3339))
	return plain, tok, err
}

const apiTokenLastUsedThrottle = 60 * time.Second

func (s *MetaStore) ensureAPITokenFlushWorker() {
	if s.closed.Load() || s.tokStopCh == nil || s.tokDoneCh == nil {
		return
	}
	s.tokBgOnce.Do(func() {
		s.tokBgStarted.Store(true)
		go func() {
			defer close(s.tokDoneCh)
			tk := time.NewTicker(15 * time.Second)
			defer tk.Stop()
			for {
				select {
				case <-s.tokStopCh:
					return
				case <-s.tokWakeCh:
					_ = s.FlushAPITokenLastUsed()
				case <-tk.C:
					_ = s.FlushAPITokenLastUsed()
				}
			}
		}()
	})
}

func (s *MetaStore) touchAPITokenLastUsed(tokenID string, now time.Time) {
	if tokenID == "" || s.closed.Load() {
		return
	}
	nowUTC := now.UTC()
	shouldWake := false
	s.tokUseMu.Lock()
	if s.tokLatest == nil {
		s.tokLatest = make(map[string]time.Time)
	}
	if cur, ok := s.tokLatest[tokenID]; !ok || nowUTC.After(cur) {
		s.tokLatest[tokenID] = nowUTC
	}
	if s.tokLastEnqueued == nil {
		s.tokLastEnqueued = make(map[string]time.Time)
	}
	last, ok := s.tokLastEnqueued[tokenID]
	if !ok || nowUTC.Sub(last) >= apiTokenLastUsedThrottle {
		s.tokLastEnqueued[tokenID] = nowUTC
		if s.tokPending == nil {
			s.tokPending = make(map[string]time.Time)
		}
		s.tokPending[tokenID] = nowUTC
		shouldWake = true
	}
	s.tokUseMu.Unlock()
	if shouldWake {
		s.ensureAPITokenFlushWorker()
		if s.tokWakeCh != nil {
			select {
			case s.tokWakeCh <- struct{}{}:
			default:
			}
		}
	}
}

// FlushAPITokenLastUsed 将节流队列中待落盘的 api_tokens.last_used_at 在单事务内批量更新。
func (s *MetaStore) FlushAPITokenLastUsed() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.tokUseMu.Lock()
	if len(s.tokPending) == 0 {
		s.tokUseMu.Unlock()
		return nil
	}
	batch := s.tokPending
	s.tokPending = make(map[string]time.Time, len(batch))
	s.tokUseMu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE api_tokens SET last_used_at = ? WHERE id = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for id, ts := range batch {
		if _, err := stmt.Exec(ts.UTC().Format(time.RFC3339Nano), id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func cloneAPIToken(in model.APIToken) *model.APIToken {
	cp := in
	cp.AllowedTags = cloneStringSlice(in.AllowedTags)
	cp.AllowedHosts = cloneStringSlice(in.AllowedHosts)
	if in.ExpiresAt != nil {
		t := *in.ExpiresAt
		cp.ExpiresAt = &t
	}
	if in.LastUsedAt != nil {
		t := *in.LastUsedAt
		cp.LastUsedAt = &t
	}
	return &cp
}

func (s *MetaStore) evictAPITokenCacheByHash(tokHash string) {
	s.apiTokCacheMu.Lock()
	s.apiTokCacheGen++
	delete(s.apiTokCache, tokHash)
	s.apiTokCacheMu.Unlock()
}

func (s *MetaStore) evictAPITokenCacheByID(id string) {
	s.apiTokCacheMu.Lock()
	s.apiTokCacheGen++
	for k, v := range s.apiTokCache {
		if v.tok.ID == id {
			delete(s.apiTokCache, k)
		}
	}
	s.apiTokCacheMu.Unlock()
}

func (s *MetaStore) storeAPITokenCache(tokHash string, entry cachedAPIToken, gen uint64, now time.Time) {
	s.apiTokCacheMu.Lock()
	defer s.apiTokCacheMu.Unlock()
	if s.apiTokCacheGen != gen {
		return
	}
	if s.apiTokCache == nil {
		s.apiTokCache = make(map[string]cachedAPIToken, 32)
	}
	if len(s.apiTokCache) >= maxAuthCacheEntries {
		for k, v := range s.apiTokCache {
			if v.hasExpiry && now.After(v.expiresAt) {
				delete(s.apiTokCache, k)
			}
		}
		if len(s.apiTokCache) >= maxAuthCacheEntries {
			for k := range s.apiTokCache {
				delete(s.apiTokCache, k)
				if len(s.apiTokCache) < maxAuthCacheEntries {
					break
				}
			}
		}
	}
	s.apiTokCache[tokHash] = entry
}

func (s *MetaStore) AuthenticateAPIToken(plain string) (*model.APIToken, error) {
	tokHash := SHA256Hex(plain)
	now := s.nowUTC()
	s.apiTokCacheMu.RLock()
	gen := s.apiTokCacheGen
	cached, hit := s.apiTokCache[tokHash]
	s.apiTokCacheMu.RUnlock()
	if hit {
		if cached.hasExpiry && now.After(cached.expiresAt) {
			s.evictAPITokenCacheByHash(tokHash)
			return nil, errors.New("token expired")
		}
		s.touchAPITokenLastUsed(cached.tok.ID, now)
		return cloneAPIToken(cached.tok), nil
	}

	var raw string
	var rev int
	var expStr sql.NullString
	err := s.ro().QueryRow(`SELECT data_json, revoked, expires_at FROM api_tokens WHERE token_hash = ?`, tokHash).Scan(&raw, &rev, &expStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if rev == 1 {
		return nil, errors.New("token revoked")
	}
	var hasExpiry bool
	var expiresAt time.Time
	if expStr.Valid && expStr.String != "" {
		hasExpiry = true
		expiresAt = parseTime(expStr.String)
		if now.After(expiresAt) {
			return nil, errors.New("token expired")
		}
	}
	var tok model.APIToken
	if err := json.Unmarshal([]byte(raw), &tok); err != nil {
		return nil, err
	}
	s.storeAPITokenCache(tokHash, cachedAPIToken{
		tok:       *cloneAPIToken(tok),
		hasExpiry: hasExpiry,
		expiresAt: expiresAt,
	}, gen, now)
	s.touchAPITokenLastUsed(tok.ID, now)
	return &tok, nil
}

func (s *MetaStore) ListAPITokens() ([]model.APIToken, error) {
	rows, err := s.ro().Query(`SELECT data_json, revoked, last_used_at FROM api_tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.APIToken{}
	s.tokUseMu.Lock()
	hasMem := len(s.tokLatest) > 0
	s.tokUseMu.Unlock()
	for rows.Next() {
		var raw string
		var rev int
		var lu sql.NullString
		if rows.Scan(&raw, &rev, &lu) == nil {
			var tok model.APIToken
			if json.Unmarshal([]byte(raw), &tok) == nil {
				tok.Revoked = rev == 1
				if lu.Valid && lu.String != "" {
					t := parseTime(lu.String)
					tok.LastUsedAt = &t
				}
				if hasMem {
					s.tokUseMu.Lock()
					if mt, ok := s.tokLatest[tok.ID]; ok && (tok.LastUsedAt == nil || mt.After(*tok.LastUsedAt)) {
						cp := mt
						tok.LastUsedAt = &cp
					}
					s.tokUseMu.Unlock()
				}
				out = append(out, tok)
			}
		}
	}
	return out, nil
}

func (s *MetaStore) RevokeAPIToken(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.nowUTC()
	nowStr := now.Format(time.RFC3339Nano)
	if _, err := tx.Exec(`UPDATE api_tokens SET revoked = 1 WHERE id = ?`, id); err != nil {
		return err
	}
	outboxItems, err := s.revokeDirectSSHBySessionTx(tx, MCPSSHSessionPrefix+id, "mcp_token_revoked", now, nowStr)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.evictAPITokenCacheByID(id)
	s.emitSSHRevokeQueued(outboxItems)
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func (s *MetaStore) WriteAudit(actor, sourceIP, action, resource, detail, result string) {
	_, _ = s.db.Exec(`INSERT INTO audit_logs(at, actor, source_ip, action, resource, detail, result) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		s.nowRFC3339(), actor, sourceIP, action, resource, detail, result)
}

func (s *MetaStore) ListAudits(limit int) ([]model.AuditEntry, error) {
	items, _, err := s.ListAuditsWithMore(limit)
	return items, err
}

func (s *MetaStore) execBatchedDelete(stmtSQL string, args ...any) (int64, error) {
	const batchLimit = 500
	var total int64
	fullArgs := make([]any, len(args)+1)
	copy(fullArgs, args)
	fullArgs[len(args)] = batchLimit
	for {
		tx, err := s.db.Begin()
		if err != nil {
			return total, err
		}
		res, err := tx.Exec(stmtSQL, fullArgs...)
		if err != nil {
			_ = tx.Rollback()
			return total, err
		}
		n, _ := res.RowsAffected()
		if err := tx.Commit(); err != nil {
			return total, err
		}
		total += n
		if n < batchLimit {
			break
		}
	}
	return total, nil
}

// PurgeOldHistory 定期按每表独立小事务（LIMIT 500）低停顿清理元库超期历史记录（O-20 / B12）。
func (s *MetaStore) PurgeOldHistory(keepDays int) (int64, error) {
	if keepDays <= 0 {
		keepDays = 90
	}
	now := s.nowUTC()
	cutoff := now.AddDate(0, 0, -keepDays).Format(time.RFC3339)
	nowStr := now.Format(time.RFC3339)

	queries := []struct {
		name string
		sql  string
		args []any
	}{
		// 仅清理本构建可见且已结束的运行（step_attempts 与 step_attempt_chunks 随 ON DELETE CASCADE 级联清理）
		{"task_runs", `DELETE FROM task_runs WHERE rowid IN (SELECT rowid FROM task_runs WHERE created_at < ? AND status NOT IN ('queued', 'running')` + s.taskPolicy.runFilter + ` LIMIT ?)`, []any{cutoff}},
		{"step_attempts", `DELETE FROM step_attempts WHERE rowid IN (SELECT rowid FROM step_attempts WHERE started_at < ? AND run_id NOT IN (SELECT id FROM task_runs) LIMIT ?)`, []any{cutoff}},
		{"step_attempt_chunks", `DELETE FROM step_attempt_chunks WHERE attempt_id IN (SELECT DISTINCT c.attempt_id FROM step_attempt_chunks c LEFT JOIN step_attempts a ON a.id = c.attempt_id WHERE a.id IS NULL LIMIT ?)`, nil},
		{"audit_logs", `DELETE FROM audit_logs WHERE rowid IN (SELECT rowid FROM audit_logs WHERE at < ? LIMIT ?)`, []any{cutoff}},
		// 保留 pending/firing 活跃告警，拆去 COALESCE 以命中 idx_incidents_state_resolved / idx_incidents_state
		{"alert_incidents_resolved", `DELETE FROM alert_incidents WHERE rowid IN (SELECT rowid FROM alert_incidents WHERE state IN ('resolved', 'notified') AND resolved_at IS NOT NULL AND resolved_at < ?` + incidentFilter() + ` LIMIT ?)`, []any{cutoff}},
		{"alert_incidents_started", `DELETE FROM alert_incidents WHERE rowid IN (SELECT rowid FROM alert_incidents WHERE state IN ('resolved', 'notified') AND resolved_at IS NULL AND started_at < ?` + incidentFilter() + ` LIMIT ?)`, []any{cutoff}},
		{"outbox_events", `DELETE FROM outbox_events WHERE rowid IN (SELECT rowid FROM outbox_events WHERE status IN ('done', 'dead') AND created_at < ?` + outboxFilter("") + ` LIMIT ?)`, []any{cutoff}},
		{"web_sessions", `DELETE FROM web_sessions WHERE rowid IN (SELECT rowid FROM web_sessions WHERE expires_at < ? LIMIT ?)`, []any{nowStr}},
		{"bootstrap_tokens", `DELETE FROM bootstrap_tokens WHERE rowid IN (SELECT rowid FROM bootstrap_tokens WHERE expires_at < ? LIMIT ?)`, []any{cutoff}},
		// 已自然过期的吊销/替代墓碑可安全清理
		{"agent_installations", `DELETE FROM agent_installations WHERE rowid IN (SELECT rowid FROM agent_installations WHERE status IN ('revoked', 'superseded') AND expires_at < ? LIMIT ?)`, []any{nowStr}},
		// 已结束的直连 SSH Grant、连接与已投递/过期的 Outbox 清理
		{"direct_ssh_grants", `DELETE FROM direct_ssh_grants WHERE rowid IN (SELECT rowid FROM direct_ssh_grants WHERE status != 'prepared' AND created_at < ? LIMIT ?)`, []any{cutoff}},
		{"direct_ssh_connections", `DELETE FROM direct_ssh_connections WHERE rowid IN (SELECT rowid FROM direct_ssh_connections WHERE status != 'active' AND started_at < ? LIMIT ?)`, []any{cutoff}},
		{"direct_ssh_revokes", `DELETE FROM direct_ssh_revokes WHERE rowid IN (SELECT rowid FROM direct_ssh_revokes WHERE (status != 'pending' AND created_at < ?) OR expires_at < ? LIMIT ?)`, []any{cutoff, nowStr}},
	}

	var total int64
	for _, q := range queries {
		n, err := s.execBatchedDelete(q.sql, q.args...)
		total += n
		if err != nil {
			return total, err
		}
	}
	if total > 0 {
		_, _ = s.db.Exec(`PRAGMA incremental_vacuum(256)`)
		_, _ = s.db.Exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	}
	return total, nil
}

const (
	maxAdhocRunSnapshotBytes     = 16 * 1024 // adhoc 临时命令快照上限 16KB，防超长内联脚本把元库撑爆
	maxRunSnapshotBytes          = 64 * 1024 // 运行快照上限 64KB
	maxSnapshotFieldPreviewBytes = 2048      // 截断字段保留前缀长度
)

// sanitizeRunSnapshotJSON 在落盘 task_runs.snapshot_json 前对超大载荷（尤其 adhoc 内联大脚本）做结构化裁剪，
// 保持合法 JSON 与审计元数据完整，杜绝单条记录占用 MB 级元库空间。
func sanitizeRunSnapshotJSON(source, raw string) string {
	limit := maxRunSnapshotBytes
	if source == "adhoc" || source == "" {
		limit = maxAdhocRunSnapshotBytes
	}
	if len(raw) <= limit {
		return raw
	}
	var obj any
	if err := json.Unmarshal([]byte(raw), &obj); err == nil {
		trimmed := truncateLargeJSONStrings(obj, maxSnapshotFieldPreviewBytes)
		if b, merr := json.Marshal(trimmed); merr == nil && len(b) <= limit {
			return string(b)
		}
	}
	preview := raw
	if len(preview) > maxSnapshotFieldPreviewBytes {
		preview = preview[:maxSnapshotFieldPreviewBytes]
	}
	fallback, _ := json.Marshal(map[string]any{
		"truncated":      true,
		"source":         source,
		"original_bytes": len(raw),
		"preview":        preview,
	})
	return string(fallback)
}

func truncateLargeJSONStrings(v any, maxStrLen int) any {
	switch x := v.(type) {
	case string:
		if len(x) <= maxStrLen {
			return x
		}
		return fmt.Sprintf("%s\n...[truncated %d bytes for storage efficiency]", x[:maxStrLen], len(x)-maxStrLen)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = truncateLargeJSONStrings(val, maxStrLen)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = truncateLargeJSONStrings(val, maxStrLen)
		}
		return out
	default:
		return v
	}
}
