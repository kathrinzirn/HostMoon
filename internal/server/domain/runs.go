package domain

import (
	"context"
	"encoding/json"
	"strings"

	"hostmoon/pkg/model"
)

// TaskHostIDs 提取任务全部步骤涉及的所有主机 ID（含执行目标、传输源/目标与中继节点）。
func TaskHostIDs(t *model.Task) []string {
	if t == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	for _, st := range t.Steps {
		for _, hid := range st.HostIDs {
			add(hid)
		}
		add(st.SourceHostID)
		add(st.DestinationHostID)
		add(st.RelayHostID)
	}
	return out
}

func runHostIDs(run *model.TaskRun) []string {
	if run == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	for _, a := range run.Attempts {
		add(a.HostID)
	}
	if run.SnapshotJSON != "" {
		var snap model.Task
		if json.Unmarshal([]byte(run.SnapshotJSON), &snap) == nil {
			for _, id := range TaskHostIDs(&snap) {
				add(id)
			}
		}
	}
	return out
}

// FilterTaskRunsForCaller 按执行记录和快照中的所有主机批量鉴权，未开始的运行单独核对快照。
func (s *Service) FilterTaskRunsForCaller(caller Caller, runs []model.TaskRun) []model.TaskRun {
	if !caller.IsHostScoped() || len(runs) == 0 {
		return runs
	}
	runIDs := make([]string, 0, len(runs))
	for _, r := range runs {
		if r.ID != "" {
			runIDs = append(runIDs, r.ID)
		}
	}
	batchMap, err := s.Meta.ListRunHostIDs(context.Background(), runIDs)
	if err != nil {
		batchMap = nil
	}
	out := make([]model.TaskRun, 0, len(runs))
	for _, r := range runs {
		var hids []string
		if batchMap != nil {
			hids = batchMap[r.ID]
		}
		if len(hids) == 0 {
			full, err := s.Meta.GetTaskRun(r.ID)
			if err != nil {
				continue
			}
			hids = runHostIDs(full)
		}
		if len(hids) == 0 {
			continue
		}
		if s.Authorize(caller, model.ScopeReadOnly, hids...) == nil {
			out = append(out, r)
		}
	}
	return out
}

func (s *Service) RedispatchFromRun(ctx context.Context, caller Caller, runID, idemKey string) (*model.TaskRun, error) {
	oldRun, err := s.Meta.GetTaskRun(runID)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeTargetHosts(caller, model.ScopeOpsStandard, runHostIDs(oldRun)); err != nil {
		return nil, err
	}
	run, err := s.Sched.RedispatchFromRun(ctx, runID, caller.Actor, idemKey)
	if err != nil {
		return nil, err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "run.redispatch", runID, "new_run="+run.ID, "ok")
	return run, nil
}

func (s *Service) ReconcileRun(ctx context.Context, caller Caller, runID, resolution string) (*model.TaskRun, error) {
	oldRun, err := s.Meta.GetTaskRun(runID)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeTargetHosts(caller, model.ScopeOpsStandard, runHostIDs(oldRun)); err != nil {
		return nil, err
	}
	run, err := s.Sched.ReconcileRun(ctx, runID, resolution, caller.Actor)
	if err != nil {
		return nil, err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "run.reconcile", runID, "status="+string(run.Status), "ok")
	return run, nil
}

func (s *Service) CancelRun(caller Caller, runID string) error {
	oldRun, err := s.Meta.GetTaskRun(runID)
	if err != nil {
		return err
	}
	if err := s.authorizeTargetHosts(caller, model.ScopeOpsStandard, runHostIDs(oldRun)); err != nil {
		return err
	}
	if err := s.Sched.CancelRun(runID); err != nil {
		return err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "run.cancel", runID, "", "ok")
	return nil
}
