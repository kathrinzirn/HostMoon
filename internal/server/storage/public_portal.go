package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"hostmoon/pkg/model"
)

var ErrPublicPortalConflict = errors.New("游客面板配置已被其他操作更新，请重新读取后再发布")

// UpdatePublicPortal 在同一个 SQLite 写事务内读基线、合并变更、递增版本。
// update 只处理本地字段，不读取缓存，也不发起其他数据库操作。
func (s *MetaStore) UpdatePublicPortal(expected int64, update func(*model.PublicPortalConfig) error) (model.PublicPortalConfig, error) {
	var zero, current model.PublicPortalConfig
	tx, err := s.db.Begin()
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRow(`SELECT value_json FROM settings WHERE key = 'public_portal'`).Scan(&raw)
	if err == nil {
		if err := json.Unmarshal([]byte(raw), &current); err != nil {
			return zero, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return zero, err
	}
	if expected != current.ProjectionVersion {
		s.invalidateSettingCache("public_portal")
		return zero, ErrPublicPortalConflict
	}
	if current.ProjectionVersion == math.MaxInt64 {
		return zero, errors.New("游客面板版本已达到上限")
	}
	nextVersion := current.ProjectionVersion + 1
	previous := current
	current = publicPortalForBuild(current)
	if err := update(&current); err != nil {
		return zero, err
	}
	if !model.NetworkEnabled() {
		// 模块关闭期间不更新原先的展示范围，避免丢失白名单或意外放开来源。
		current.ShowNetworkTab = previous.ShowNetworkTab
		current.ShowCompareInPublic = previous.ShowCompareInPublic
		current.ShowMeshInPublic = previous.ShowMeshInPublic
		current.ShowChinaTraces = previous.ShowChinaTraces
		current.ShowGlobalTraces = previous.ShowGlobalTraces
		current.ShowNetworkAlerts = previous.ShowNetworkAlerts
		current.PublicChinaSourceHostIDs = previous.PublicChinaSourceHostIDs
		current.PublicGlobalSourceHostIDs = previous.PublicGlobalSourceHostIDs
		current.NetworkSourcesSplit = previous.NetworkSourcesSplit
		current.GlobalMeshOnlySelected = previous.GlobalMeshOnlySelected
	}
	current.ProjectionVersion = nextVersion
	current.UpdatedAt = s.nowUTC()
	updated, err := marshalPublicPortal(current, raw)
	if err != nil {
		return zero, err
	}
	if _, err := tx.Exec(`INSERT INTO settings(key, value_json, updated_at) VALUES ('public_portal', ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`,
		string(updated), current.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	s.invalidateSettingCache("public_portal")
	return publicPortalForBuild(current), nil
}

// 模块关闭时模型中没有对应字段。仅保留旧库原值，不接受本次编辑对该字段的修改。
func marshalPublicPortal(cfg model.PublicPortalConfig, previous string) ([]byte, error) {
	if model.ServiceProbeEnabled() || previous == "" {
		return json.Marshal(cfg)
	}
	var stored struct {
		Services json.RawMessage `json:"show_services_tab"`
	}
	if err := json.Unmarshal([]byte(previous), &stored); err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		model.PublicPortalConfig
		Services json.RawMessage `json:"show_services_tab,omitempty"`
	}{cfg, stored.Services})
}

func publicPortalForBuild(cfg model.PublicPortalConfig) model.PublicPortalConfig {
	if !model.NetworkEnabled() {
		cfg.ShowNetworkTab = false
		cfg.ShowCompareInPublic = false
		cfg.ShowMeshInPublic = false
		cfg.ShowChinaTraces = false
		cfg.ShowGlobalTraces = false
		cfg.ShowNetworkAlerts = new(bool)
		cfg.PublicChinaSourceHostIDs = nil
		cfg.PublicGlobalSourceHostIDs = nil
		cfg.NetworkSourcesSplit = false
		cfg.GlobalMeshOnlySelected = false
	}
	return cfg
}
