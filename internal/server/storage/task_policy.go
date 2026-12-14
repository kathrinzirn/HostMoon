package storage

import (
	"database/sql"
	"slices"
	"strings"

	"hostmoon/pkg/model"
)

// 即时命令、文件传输及其手工重跑共用运行表。旧库中的其他来源不能参与恢复。
var immediateRunSources = []string{"adhoc", "mcp", "manual", "api", "web", "file_transfer"}

// IsImmediateRun 校验即时命令和文件传输共用的运行标识。
func IsImmediateRun(r *model.TaskRun) bool {
	return r != nil && r.TaskID == "" && r.TaskRevision == 0 && r.ScheduledFor == nil && slices.Contains(immediateRunSources, r.Source)
}

// taskPolicySQL 在开库时生成一次。可选策略列随运行快照一起写入。
// 缺少策略实现时，不允许把已有受管记录当作普通命令执行。
type taskPolicySQL struct {
	column, value, runFilter string
}

func (s *MetaStore) initTaskPolicy() error {
	p := &s.taskPolicy
	if p.column != "" {
		return nil
	}
	var err error
	p.runFilter, err = inactiveActionFilter(s.db, "task_runs")
	if err != nil {
		return err
	}
	if !model.AutomationEnabled() {
		p.runFilter += ` AND task_id='' AND task_revision=0 AND scheduled_for IS NULL AND source IN ('` + strings.Join(immediateRunSources, "','") + `')`
	}
	return nil
}

// 旧库可能来自启用更多模块的构建。只引用库中确实存在的列，保留列值和原始运行状态。
func inactiveActionFilter(db *sql.DB, table string) (string, error) {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?) WHERE name GLOB '*_action'`, table)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var filter string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return "", err
		}
		filter += ` AND "` + strings.ReplaceAll(column, `"`, `""`) + `"=''`
	}
	return filter, rows.Err()
}
