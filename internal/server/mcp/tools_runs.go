package mcp

import (
	"context"
	"encoding/json"
	"time"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/model"
)

func (s *Server) handleExecCommand(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID         string         `json:"host_id"`
		Kind           model.StepKind `json:"kind"`
		Script         string         `json:"script"`
		RunAsUser      string         `json:"run_as_user"`
		TimeoutSec     int            `json:"timeout_sec"`
		WaitSeconds    int            `json:"wait_seconds"`
		IdempotencyKey string         `json:"idempotency_key"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	if a.WaitSeconds <= 0 {
		a.WaitSeconds = 10
	}
	if a.WaitSeconds > 60 {
		a.WaitSeconds = 60
	}
	run, err := s.svc.ExecAdhoc(ctx, caller, a.HostID, a.Kind, a.Script, a.RunAsUser, a.TimeoutSec, a.IdempotencyKey)
	if err != nil {
		return wrapErr(nil, err)
	}
	deadline := time.Now().Add(time.Duration(a.WaitSeconds) * time.Second)
	backoff := [5]time.Duration{
		20 * time.Millisecond,
		40 * time.Millisecond,
		80 * time.Millisecond,
		150 * time.Millisecond,
		250 * time.Millisecond,
	}
	step := 0
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		cur, err := s.svc.Meta.GetTaskRun(run.ID)
		if err == nil && cur.Status != model.RunQueued && cur.Status != model.RunRunning {
			return cur, false
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return cur, false
		}
		wait := backoff[step]
		if step < len(backoff)-1 {
			step++
		}
		if wait > rem {
			wait = rem
		}
		if timer == nil {
			timer = time.NewTimer(wait)
		} else {
			timer.Reset(wait)
		}
		select {
		case <-ctx.Done():
			return wrapErr(nil, ctx.Err())
		case <-timer.C:
		}
	}
}

func (s *Server) handleFileTransfer(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		SourceHostID      string                  `json:"source_host_id"`
		DestinationHostID string                  `json:"destination_host_id"`
		SourcePath        string                  `json:"source_path"`
		DestinationPath   string                  `json:"destination_path"`
		RouteMode         model.TransferRouteMode `json:"route_mode"`
		IPFamily          model.TransferIPFamily  `json:"ip_family"`
		RelayHostID       string                  `json:"relay_host_id"`
		MaxBytes          int64                   `json:"max_bytes"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	return wrapErr(s.svc.StartFileTransfer(ctx, caller, a.SourceHostID, a.DestinationHostID, a.SourcePath, a.DestinationPath, a.RouteMode, a.RelayHostID, a.MaxBytes, "mcp", a.IPFamily))
}

func (s *Server) handleRunQuery(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action         string `json:"action"`
		RunID          string `json:"run_id"`
		HostID         string `json:"host_id"`
		Status         string `json:"status"`
		Limit          int    `json:"limit"`
		Resolution     string `json:"resolution"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "cancel", "redispatch", "reconcile":
		if err := s.svc.Authorize(caller, model.ScopeOpsStandard); err != nil {
			return wrapErr(nil, err)
		}
	}
	switch a.Action {
	case "list":
		if a.HostID != "" {
			if err := s.svc.Authorize(caller, model.ScopeReadOnly, a.HostID); err != nil {
				return wrapErr(nil, err)
			}
		}
		var taskID string
		runs, err := s.svc.Meta.ListTaskRuns(taskID, a.HostID, a.Status, a.Limit)
		if err != nil {
			return wrapErr(nil, err)
		}
		return s.svc.FilterTaskRunsForCaller(caller, runs), false
	case "get":
		run, err := s.svc.Meta.GetTaskRun(a.RunID)
		if err != nil {
			return wrapErr(nil, err)
		}
		if caller.IsHostScoped() {
			filtered := s.svc.FilterTaskRunsForCaller(caller, []model.TaskRun{*run})
			if len(filtered) == 0 {
				return wrapErr(nil, domain.ErrForbidden)
			}
		}
		return run, false
	case "cancel":
		// P0-1：取消运行强制要求 ops_standard 与目标主机权限
		return wrapErr(map[string]any{"cancel_requested": true}, s.svc.CancelRun(caller, a.RunID))
	case "redispatch":
		return wrapErr(s.svc.RedispatchFromRun(ctx, caller, a.RunID, a.IdempotencyKey))
	case "reconcile":
		return wrapErr(s.svc.ReconcileRun(ctx, caller, a.RunID, a.Resolution))
	}
	return map[string]any{"error": "unsupported run action"}, true
}
