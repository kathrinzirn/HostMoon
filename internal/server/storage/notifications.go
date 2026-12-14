package storage

import (
	"database/sql"
	"time"

	"hostmoon/pkg/model"
)

type Delivery struct {
	model.OutboxEvent
	Priority int
}

const ordinaryTopics = "('incident.firing','incident.resolved','task.notified','incident.test','transfer.progress')"

func extendedDeliveriesEnabled() bool {
	enabled := false
	return enabled
}

// 部分模块会用附加内容更新尚未发出的渠道副本。切换到只支持普通告警的版本时，
// 仅用同一事件的原始广播还原首报，保留 ID、顺序、重试次数、优先级和已有租约。
// 独立的跟进消息没有对应的首报广播，不能转成普通通知。
func restoreOriginalDeliveries(tx *sql.Tx) error {
	if extendedDeliveriesEnabled() {
		return nil
	}
	_, err := tx.Exec(`UPDATE outbox_events AS d
		SET topic=original.topic, payload_json=original.payload_json
		FROM outbox_events AS original
		WHERE d.status IN ('pending','sending') AND d.channel_id!='' AND d.topic NOT IN ` + ordinaryTopics + `
		AND original.id=CASE WHEN json_valid(d.payload_json) THEN json_extract(d.payload_json,'$.event_id') END
		AND d.id=original.id||'_'||d.channel_id
		AND original.channel_id='' AND original.status='done' AND original.topic IN ('incident.firing','task.notified')
		AND CASE WHEN json_valid(original.payload_json) THEN json_extract(original.payload_json,'$.incident.id') END
		  = CASE WHEN json_valid(d.payload_json) THEN json_extract(d.payload_json,'$.incident.id') END` + outboxFilter("original."))
	return err
}

// outboxFilter 在按渠道排序前排除本构建无法处理的旧投递，
// 保留其原始状态，避免重试队列中这些事件阻塞普通告警。
func outboxFilter(prefix string) string {
	filter := ""
	if !extendedDeliveriesEnabled() {
		filter = " AND " + prefix + "topic IN " + ordinaryTopics
	}
	// task.notified 也用于证书等系统事件，只按事件内的规则类型判断。
	payload := prefix + "payload_json"
	kind := "CASE WHEN json_valid(" + payload + ") THEN COALESCE(json_extract(" + payload + ",'$.incident.rule_kind'),'') ELSE '' END"
	return filter + alertKindFilter(kind)
}

// 旧库的原始广播可能已超出保留期。此时不能还原首报，也不能让同一事件的
// 恢复通知越过待发首报。独立跟进的 ID 使用自己的前缀，不阻塞恢复。
func deliveryOrderFilter() string {
	if extendedDeliveriesEnabled() {
		return ""
	}
	return " AND (prev.topic IN " + ordinaryTopics + " OR prev.id GLOB 'ev_*')"
}

// 只取每个空闲渠道的第一条可投递记录。相同事件的恢复、后续更新必须排在原告警之后，
// 其他事件可以在该告警退避期间继续发送。窗口排序只读 rowid，不复制整批消息正文。
func (s *MetaStore) ReadyDeliveries(now time.Time, slots int) ([]Delivery, error) {
	rows, err := s.ro().Query(`WITH ranked AS (
   SELECT o.rowid AS rid, row_number() OVER (PARTITION BY o.channel_id ORDER BY o.priority DESC,o.due_ms,o.rowid) AS pos
   FROM outbox_events o
   WHERE o.status IN ('pending','sending') AND o.due_ms<=? AND o.channel_id!=''`+outboxFilter("o.")+`
   AND NOT EXISTS(SELECT 1 FROM outbox_events lease WHERE lease.status='sending'
       AND lease.channel_id=o.channel_id AND lease.due_ms>?)
   AND (o.topic IN ('incident.firing','task.notified') OR NOT EXISTS(
     SELECT 1 FROM outbox_events prev WHERE prev.channel_id=o.channel_id AND prev.rowid<o.rowid
     AND prev.status IN ('pending','sending')`+deliveryOrderFilter()+`
     AND CASE WHEN json_valid(prev.payload_json) THEN json_extract(prev.payload_json,'$.incident.id') END
       = CASE WHEN json_valid(o.payload_json) THEN json_extract(o.payload_json,'$.incident.id') END))
   )
   SELECT o.rowid,o.id,o.topic,o.channel_id,o.payload_json,o.attempts,o.priority
   FROM ranked JOIN outbox_events o ON o.rowid=ranked.rid
   WHERE pos=1 ORDER BY o.priority DESC,o.due_ms,o.rowid LIMIT ?`, now.UnixMilli(), now.UnixMilli(), slots)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Delivery
	for rows.Next() {
		var d Delivery
		if err = rows.Scan(&d.Seq, &d.ID, &d.Topic, &d.ChannelID, &d.PayloadJSON, &d.Attempts, &d.Priority); err != nil {
			return nil, err
		}
		jobs = append(jobs, d)
	}
	return jobs, rows.Err()
}

// ListChannelStatus 仅在查看渠道时统计积压，不增加投递路径的读开销。
func (s *MetaStore) ListChannelStatus() ([]model.AlertChannel, error) {
	channels, err := s.ListAlertChannels()
	if err != nil || len(channels) == 0 {
		return channels, err
	}
	rows, err := s.ro().Query(`SELECT channel_id,count(*),MIN(created_at),
    MIN(due_ms) FILTER (WHERE status='pending' AND attempts>0)
    FROM outbox_events WHERE status IN ('pending','sending') AND channel_id!=''` + outboxFilter("") + ` GROUP BY channel_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[string]*model.ChannelBacklog)
	for rows.Next() {
		var id, oldest string
		var next sql.NullInt64
		var b model.ChannelBacklog
		if err = rows.Scan(&id, &b.Count, &oldest, &next); err != nil {
			return nil, err
		}
		b.OldestAt = parseTime(oldest)
		b.NextRetryMs = next.Int64
		byID[id] = &b
	}
	for i := range channels {
		channels[i].Backlog = byID[channels[i].ID]
	}
	return channels, rows.Err()
}
