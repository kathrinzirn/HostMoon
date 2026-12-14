package storage

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// EventBounds 固定一轮回放的上界。过期的事件 ID 从最早保留记录重新开始。
func (s *MetaStore) EventBounds(ctx context.Context, cursor string) (after, head int64, gap bool, err error) {
	err = s.ro().QueryRowContext(ctx, "SELECT COALESCE(MAX(rowid),0) FROM outbox_events").Scan(&head)
	if err != nil {
		return
	}
	if cursor == "" {
		return head, head, false, nil
	}
	if raw, ok := strings.CutPrefix(cursor, "scan:"); ok {
		after, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || after < 0 {
			return 0, head, false, errors.New("无效的回放游标")
		}
		if after > head {
			return 0, head, true, nil
		}
		if after != 0 {
			var exists bool
			err = s.ro().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM outbox_events WHERE rowid=?)", after).Scan(&exists)
			if err == nil && !exists {
				return 0, head, true, nil
			}
		}
		return
	}
	err = s.ro().QueryRowContext(ctx, "SELECT rowid FROM outbox_events WHERE id=?", cursor).Scan(&after)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, head, true, nil
	}
	return
}

type LogEvent struct {
	Seq  int64
	ID   string
	Data []byte
}

// EventBatch 只查持久事件，渠道投递副本不会占用分页名额。
func (s *MetaStore) EventBatch(ctx context.Context, after, head int64, limit int) ([]LogEvent, error) {
	rows, err := s.ro().QueryContext(ctx, `SELECT rowid,id,payload_json FROM outbox_events
 WHERE rowid>? AND rowid<=? AND channel_id=''`+outboxFilter("")+` ORDER BY rowid LIMIT ?`, after, head, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogEvent
	for rows.Next() {
		var ev LogEvent
		if err := rows.Scan(&ev.Seq, &ev.ID, &ev.Data); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}
