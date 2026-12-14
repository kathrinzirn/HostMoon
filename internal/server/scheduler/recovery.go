package scheduler

import (
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

const reconcileWindow = 24 * time.Hour

// NormalizeStepTargets 与预览采用相同的主机 ID 规则。每一步单独去重，
// 保留首次出现的顺序和跨步骤对同一主机的多次操作。
func NormalizeStepTargets(task *model.Task) {
	for i, step := range task.Steps {
		if len(step.HostIDs) == 0 {
			continue
		}
		seen := make(map[string]struct{}, len(step.HostIDs))
		ids := make([]string, 0, len(step.HostIDs))
		for _, raw := range step.HostIDs {
			id := strings.TrimSpace(raw)
			if _, exists := seen[id]; id == "" || exists {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
		task.Steps[i].HostIDs = ids
	}
}

// 超长快照在元库中可能仅保留脚本前缀。兼容历史裁剪格式，禁止把预览当作可执行内容。
func decodeRunSnapshot(raw string, task *model.Task) error {
	if err := json.Unmarshal([]byte(raw), task); err != nil {
		return err
	}
	if len(task.Steps) == 0 || strings.Contains(raw, " bytes for storage efficiency]") {
		return errors.New("run snapshot is incomplete")
	}
	NormalizeStepTargets(task)
	return nil
}

// isImmediateSnapshot 同时核对运行记录和快照，避免重启或手工重跑时将旧计划当成即时操作。
func isImmediateSnapshot(task *model.Task, run *model.TaskRun) bool {
	if !storage.IsImmediateRun(run) ||
		task.ID != "" || task.Revision != 0 || task.ScheduleType != model.ScheduleOnce || len(task.Steps) != 1 {
		return false
	}
	step := task.Steps[0]
	switch step.Kind {
	case model.StepShell, model.StepPython:
		return len(step.HostIDs) == 1 && step.HostIDs[0] != ""
	case model.StepTransfer:
		return step.SourceHostID != "" && step.DestinationHostID != ""
	}
	return false
}

func (s *Scheduler) queuedSnapshot(run *model.TaskRun, task *model.Task) error {
	err := decodeRunSnapshot(run.SnapshotJSON, task)
	if err == nil && !model.AutomationEnabled() && !isImmediateSnapshot(task, run) {
		return errors.New("unsupported queued run")
	}
	return err
}

func (s *Scheduler) finishQueued(id string, status model.RunStatus, reason string) error {
	err := s.meta.FinishTaskRun(id, model.RunQueued, status, time.Now().UTC(), reason)
	if err != nil {
		log.Printf("[scheduler] finish queued run %s: %v", id, err)
	}
	return err
}

// resumeQueued 保留等待 Agent 重连的 ID，重用原运行。
func (s *Scheduler) resumeQueued(ids []string, reconnectUntil time.Time) []string {
	pending := ids[:0]
	for _, id := range ids {
		run, err := s.meta.GetTaskRun(id)
		if err != nil {
			if !errors.Is(err, storage.ErrNotFound) {
				log.Printf("[scheduler] load queued run %s: %v", id, err)
				pending = append(pending, id)
			}
			continue
		}
		if run.Status != model.RunQueued {
			continue
		}
		var task model.Task
		switch {
		case run.CancelRequested:
			err = s.finishQueued(id, model.RunCancelled, "cancelled while queued")
		case time.Since(run.CreatedAt) > reconcileWindow:
			err = s.finishQueued(id, model.RunInterrupted, "queued for over 24h before restart; review required")
		case s.queuedSnapshot(run, &task) != nil || task.ID != run.TaskID || task.Revision != run.TaskRevision:
			err = s.finishQueued(id, model.RunInterrupted, "queued snapshot incomplete or mismatched; review required")
		case time.Now().Before(reconnectUntil) && !s.hostsReady(&task):
			pending = append(pending, id)
		default:
			s.mu.Lock()
			if s.cancels[id] == nil {
				s.launchLocked(&task, *run)
			}
			s.mu.Unlock()
		}
		if err != nil {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	return pending
}

func (s *Scheduler) hostsReady(task *model.Task) bool {
	if s.gw == nil {
		return false
	}
	for _, step := range task.Steps {
		for _, id := range step.HostIDs {
			if !s.gw.IsOnline(id) {
				return false
			}
		}
		for _, id := range []string{step.SourceHostID, step.DestinationHostID, step.RelayHostID} {
			if id != "" && !s.gw.IsOnline(id) {
				return false
			}
		}
	}
	return true
}
