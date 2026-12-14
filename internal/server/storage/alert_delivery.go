package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hostmoon/pkg/model"
)

// migrateAlertDelivery 要在 due_ms、priority 两列就绪后建立索引并封存旧渠道配置。
func (s *MetaStore) migrateAlertDelivery() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS idx_outbox_ready ON outbox_events(status,priority DESC,due_ms)`); err != nil {
		return err
	}
	var v10Applied int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE version = 10`).Scan(&v10Applied); err != nil {
		return err
	}
	if v10Applied == 0 {
		if _, err = tx.Exec(`UPDATE outbox_events SET due_ms=COALESCE(CAST(unixepoch(next_try_at,'subsec')*1000 AS INTEGER),0) WHERE due_ms IS NULL`); err != nil {
			return err
		}
		if err = s.migrateChannels(tx); err != nil {
			return err
		}
	}
	if err = restoreOriginalDeliveries(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// CommitAlertEvent 在同一事务中保存告警与所有渠道投递记录。提交后才广播实时事件。
func (s *MetaStore) CommitAlertEvent(inc *model.AlertIncident, events []*model.OutboxEvent) error {
	if len(events) == 0 {
		return errors.New("事件缺少持久化投递记录")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, event := range events {
		if event == nil {
			return errors.New("告警事件不能为空")
		}
	}
	priority := 0
	if inc != nil {
		if err = saveIncident(tx, inc); err != nil {
			return err
		}
		if inc.Severity == "critical" {
			priority = 1
		}
	}
	for _, ev := range events {
		if err = enqueueOutbox(tx, ev, s.nowUTC(), priority); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *MetaStore) ClaimOutbox(ev model.OutboxEvent, now time.Time) (bool, error) {
	res, err := s.db.Exec("UPDATE outbox_events SET status='sending',due_ms=? WHERE id=? AND status IN ('pending','sending') AND due_ms<=? AND payload_json=?", now.Add(2*time.Minute).UnixMilli(), ev.ID, now.UnixMilli(), ev.PayloadJSON)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *MetaStore) encodeChannel(id string, cfg map[string]any) (string, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	sealed, err := s.vault.SealString("alert_channel:"+id, string(raw))
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]string{"vault": sealed})
	return string(b), err
}

func (s *MetaStore) decodeChannel(id, raw string) (map[string]any, error) {
	var cfg map[string]any
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, err
	}
	if v, ok := cfg["vault"].(string); ok {
		clear, err := s.vault.OpenString("alert_channel:"+id, v)
		if err != nil {
			return nil, err
		}
		cfg = nil
		if err = json.Unmarshal([]byte(clear), &cfg); err != nil {
			return nil, err
		}
	}
	normalizeStoredMention(cfg)
	return cfg, nil
}

func (s *MetaStore) migrateChannels(tx *sql.Tx) error {
	rows, err := tx.Query("SELECT id,config_json FROM alert_channels WHERE json_extract(config_json,'$.vault') IS NULL")
	if err != nil {
		return err
	}
	pending := map[string]string{}
	for rows.Next() {
		var id, raw string
		if err = rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		pending[id] = raw
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for id, raw := range pending {
		cfg, err := s.decodeChannel(id, raw)
		if err != nil {
			return err
		}
		b, err := s.encodeChannel(id, cfg)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE alert_channels SET config_json=? WHERE id=?", b, id); err != nil {
			return err
		}
	}
	return nil
}
