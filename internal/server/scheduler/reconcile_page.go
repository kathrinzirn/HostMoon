package scheduler

import (
	"context"
	"log"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

type reconcileRetry struct {
	next  time.Time
	delay time.Duration
}

type reconcileScan struct {
	busy bool
	last time.Time

	until time.Time
	after storage.PendingRunKey
	retry map[string]reconcileRetry
}

// 每个重连来源与全局定时器各自轮转。重连可以立即补收定时器刚查过的
// 离线节点，按 ID 的人工核对也不受自动退避影响。
func (s *Scheduler) beginScan(hostID string) *reconcileScan {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if s.scans == nil {
		s.scans = make(map[string]*reconcileScan)
	}
	now := time.Now().UTC()
	if hostID == "" {
		for id, state := range s.scans {
			if !state.busy && now.Sub(state.last) > reconcileWindow {
				delete(s.scans, id)
			}
		}
	}
	state := s.scans[hostID]
	if state == nil {
		state = &reconcileScan{retry: make(map[string]reconcileRetry)}
		s.scans[hostID] = state
	}
	if state.busy {
		return nil
	}
	state.busy, state.last = true, now
	return state
}

// ReconcileHostRuns 在 Agent 重连时补查一页历史未决运行。
func (s *Scheduler) ReconcileHostRuns(hostID string) {
	if hostID != "" {
		s.reconcilePage(context.Background(), hostID, 30, 15*time.Second)
	}
}

// ReconcilePendingRuns 每次最多处理 200 条近 24 小时的未决运行。
func (s *Scheduler) ReconcilePendingRuns(ctx context.Context) {
	s.reconcilePage(ctx, "", 200, 10*time.Second)
}

func (s *Scheduler) reconcilePage(ctx context.Context, hostID string, limit int, timeout time.Duration) {
	if s.gw == nil || ctx.Err() != nil {
		return
	}
	state := s.beginScan(hostID)
	if state == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		s.scanMu.Lock()
		state.busy = false
		s.scanMu.Unlock()
	}()
	if state.until.IsZero() {
		state.until = time.Now().UTC()
		for id, retry := range state.retry {
			if state.until.Sub(retry.next) > time.Minute {
				delete(state.retry, id)
			}
		}
	}
	var since time.Time
	if hostID == "" {
		since = state.until.Add(-reconcileWindow)
	}
	page, more, err := s.meta.PendingRunPage(ctx, hostID, since, state.until, state.after, limit)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[scheduler] list pending runs: %v", err)
		}
		return
	}
	for _, row := range page {
		if ctx.Err() != nil {
			return
		}
		state.after = row
		if row.CreatedAt.Before(since) || row.CreatedAt.After(state.until) {
			continue
		}
		retry := state.retry[row.ID]
		if time.Now().Before(retry.next) || row.Status == model.RunRunning && s.isRunActiveInMemory(row.ID) {
			continue
		}
		run, err := s.reconcileSingleRun(ctx, row.ID, hostID, false, "", "")
		if err == nil && run != nil && !s.isReconcilableRun(row.ID, run.Status) {
			delete(state.retry, row.ID)
			continue
		}
		retry.delay = min(time.Minute, max(3*time.Second, 2*retry.delay))
		retry.next = time.Now().Add(retry.delay)
		state.retry[row.ID] = retry
	}
	if !more {
		state.until = time.Time{}
		state.after = storage.PendingRunKey{}
	}
}
