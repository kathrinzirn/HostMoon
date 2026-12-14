package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/robfig/cron/v3"

	"hostmoon/internal/server/agentgw"
	"hostmoon/internal/server/alerting"
	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

var (
	cronParser        = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	errOutcomeUnknown = errors.New("execution outcome unknown; awaiting reconciliation")
	errAttemptStart   = errors.New("could not persist attempt start")
)

// gatewayClient 抽象调度器所需的最小网关能力（*agentgw.Gateway 天然满足，便于单测注入）。
type gatewayClient interface {
	IsOnline(hostID string) bool
	ExecOnHost(ctx context.Context, hostID string, req protocol.ExecReqMsg, onOut func(stream, data string)) (protocol.ExecResultMsg, error)
	SendExecQuery(ctx context.Context, hostID, runID string, attemptID int64) (protocol.ExecQueryRespMsg, error)
	TriggerTransferOnHost(ctx context.Context, hostID string, initMsg protocol.TransferInitMsg) (protocol.TransferReceiptMsg, error)
	SendTransferCancel(hostID, transferID, runID, reason string) error
	SendTransferQuery(ctx context.Context, hostID, transferID string) (protocol.TransferQueryRespMsg, error)
}

// attemptTransferCoordinator 可选接口：允许调度器登记活跃传输 attempt 的归属与服务端路由/链路决策摘要，
// 并按 attemptID 串行化协调 DB 终态提交、封口与 SSE 进度广播。*agentgw.Gateway 原生实现此接口。
type attemptTransferCoordinator interface {
	RegisterAttemptTransfer(attemptID int64, attemptNum int, runID, transferID, hostID, routeMode, relayName, linkSummary string)
	UnregisterAttemptTransferMeta(attemptID int64)
	CommitAttemptTransfer(attemptID int64, hostID, transferID, runID string, doneProg model.TransferProgress, receiptJSON string) error
}

// Scheduler 负责执行、跨主机传输和断线后的运行对账。
type Scheduler struct {
	meta         *storage.MetaStore
	metrics      *storage.MetricsStore
	gw           gatewayClient
	auth         *pki.Authority
	lookupIPFn   func(ctx context.Context, host string) ([]netip.Addr, error)
	qualityCache *linkQualityCache

	mu                sync.Mutex
	cancels           map[string]context.CancelFunc // runID -> cancel
	sem               chan struct{}                 // 常规/长任务并发槽
	adhocSem          chan struct{}                 // 即时命令（adhoc/mcp）独立并发槽（O-29）
	scanMu            sync.Mutex
	scans             map[string]*reconcileScan
	reconcileRunMu    sync.Mutex
	reconcileRunLocks map[string]*runLockEntry // runID -> 细粒度对账/人工结案串行锁

	outBufMu      sync.Mutex
	activeOutBufs map[int64]*attemptOutputBuffer // attemptID -> 流式输出内存批写缓冲（500ms / 16KB）
}

const (
	attemptOutFlushInterval = 500 * time.Millisecond
	attemptOutFlushBytes    = 16 * 1024
	defaultStaleAlertGrace  = 45 * time.Second
)

type attemptOutputBuffer struct {
	meta      *storage.MetaStore
	attemptID int64
	maxBytes  int

	flushMu   sync.Mutex // 串行化同 attempt 刷盘顺序，防止并发 flush 导致日志乱序
	flushErr  error
	mu        sync.Mutex
	stdout    strings.Builder
	stderr    strings.Builder
	lastFlush time.Time
	started   bool
	closed    bool
	stopCh    chan struct{}
	doneCh    chan struct{}
}

func newAttemptOutputBuffer(meta *storage.MetaStore, attemptID int64, maxBytes int) *attemptOutputBuffer {
	return &attemptOutputBuffer{
		meta:      meta,
		attemptID: attemptID,
		maxBytes:  maxBytes,
		lastFlush: time.Now(),
	}
}

func (b *attemptOutputBuffer) Append(stream, data string) {
	if b == nil || b.meta == nil || data == "" {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.flushMu.Lock()
		b.writeOutput(stream, data)
		b.flushMu.Unlock()
		return
	}
	if stream == "stderr" {
		b.stderr.WriteString(data)
	} else {
		b.stdout.WriteString(data)
	}
	if !b.started {
		b.started = true
		b.lastFlush = time.Now()
		stopCh := make(chan struct{})
		doneCh := make(chan struct{})
		b.stopCh = stopCh
		b.doneCh = doneCh
		go func() {
			defer close(doneCh)
			tk := time.NewTicker(attemptOutFlushInterval)
			defer tk.Stop()
			for {
				select {
				case <-stopCh:
					return
				case <-tk.C:
					b.Flush()
				}
			}
		}()
	}
	needFlush := b.stdout.Len()+b.stderr.Len() >= attemptOutFlushBytes || time.Since(b.lastFlush) >= attemptOutFlushInterval
	b.mu.Unlock()
	if needFlush {
		b.Flush()
	}
}

// 调用方持有 flushMu。记录首个落盘失败，即便后续分片成功也需要向 Agent 补收。
func (b *attemptOutputBuffer) writeOutput(stream, data string) {
	if err := b.meta.AppendAttemptOutput(b.attemptID, stream, data, b.maxBytes); err != nil && b.flushErr == nil {
		b.flushErr = err
	}
}

func (b *attemptOutputBuffer) Flush() {
	if b == nil || b.meta == nil {
		return
	}
	b.flushMu.Lock()
	defer b.flushMu.Unlock()
	b.mu.Lock()
	outStr := b.stdout.String()
	if outStr != "" {
		b.stdout.Reset()
	}
	errStr := b.stderr.String()
	if errStr != "" {
		b.stderr.Reset()
	}
	b.lastFlush = time.Now()
	b.mu.Unlock()

	if outStr != "" {
		b.writeOutput("stdout", outStr)
	}
	if errStr != "" {
		b.writeOutput("stderr", errStr)
	}
}

func (b *attemptOutputBuffer) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.Flush()
		return
	}
	b.closed = true
	started := b.started
	stopCh := b.stopCh
	doneCh := b.doneCh
	b.mu.Unlock()
	if started {
		close(stopCh)
		<-doneCh
	}
	b.Flush()
}

func (s *Scheduler) openAttemptOutputBuffer(attemptID int64, maxBytes int) *attemptOutputBuffer {
	buf := newAttemptOutputBuffer(s.meta, attemptID, maxBytes)
	s.outBufMu.Lock()
	if s.activeOutBufs == nil {
		s.activeOutBufs = make(map[int64]*attemptOutputBuffer)
	}
	s.activeOutBufs[attemptID] = buf
	s.outBufMu.Unlock()
	return buf
}

func (s *Scheduler) closeAttemptOutputBuffer(attemptID int64, buf *attemptOutputBuffer) error {
	if buf != nil {
		buf.Close()
	}
	s.outBufMu.Lock()
	if s.activeOutBufs != nil && s.activeOutBufs[attemptID] == buf {
		delete(s.activeOutBufs, attemptID)
	}
	s.outBufMu.Unlock()
	if buf != nil {
		buf.flushMu.Lock()
		defer buf.flushMu.Unlock()
		if buf.flushErr != nil {
			return fmt.Errorf("%w: persist output of attempt %d: %w", errOutcomeUnknown, attemptID, buf.flushErr)
		}
	}
	return nil
}

// FlushAllAttemptOutputs 强制刷盘当前全部活跃执行中的 attempt 输出缓冲。
func (s *Scheduler) FlushAllAttemptOutputs() {
	if s == nil {
		return
	}
	s.outBufMu.Lock()
	if len(s.activeOutBufs) == 0 {
		s.outBufMu.Unlock()
		return
	}
	list := make([]*attemptOutputBuffer, 0, len(s.activeOutBufs))
	for _, b := range s.activeOutBufs {
		list = append(list, b)
	}
	s.outBufMu.Unlock()
	for _, b := range list {
		b.Flush()
	}
}

type runLockEntry struct {
	mu   sync.Mutex
	refs int
}

func (s *Scheduler) lockReconcileRun(runID string) func() {
	s.reconcileRunMu.Lock()
	if s.reconcileRunLocks == nil {
		s.reconcileRunLocks = make(map[string]*runLockEntry)
	}
	ent, ok := s.reconcileRunLocks[runID]
	if !ok {
		ent = &runLockEntry{}
		s.reconcileRunLocks[runID] = ent
	}
	ent.refs++
	s.reconcileRunMu.Unlock()

	ent.mu.Lock()
	return func() {
		ent.mu.Unlock()
		s.reconcileRunMu.Lock()
		ent.refs--
		if ent.refs <= 0 {
			delete(s.reconcileRunLocks, runID)
		}
		s.reconcileRunMu.Unlock()
	}
}

// SetMetricsStore 注入网络监控时序库，用于跨主机直连与中继双段 Auto 智能链路质量优选。
func (s *Scheduler) SetMetricsStore(metrics *storage.MetricsStore) {
	s.metrics = metrics
}

func NewScheduler(meta *storage.MetaStore, gw *agentgw.Gateway, auth *pki.Authority, alerts *alerting.Engine) *Scheduler {
	var gwc gatewayClient
	if gw != nil {
		gwc = gw
	}
	return newSchedulerWithClient(meta, gwc, auth, alerts)
}

func newSchedulerWithClient(meta *storage.MetaStore, gw gatewayClient, auth *pki.Authority, alerts *alerting.Engine) *Scheduler {
	return &Scheduler{
		meta:              meta,
		gw:                gw,
		auth:              auth,
		qualityCache:      newLinkQualityCache(),
		cancels:           make(map[string]context.CancelFunc),
		sem:               make(chan struct{}, 8),
		adhocSem:          make(chan struct{}, 8),
		reconcileRunLocks: make(map[string]*runLockEntry),
		activeOutBufs:     make(map[int64]*attemptOutputBuffer),
	}
}

// ComputeNextRun 计算 Cron 任务的下一次 UTC 触发时刻。
func ComputeNextRun(expr, tzName string, from time.Time) (*time.Time, error) {
	if tzName == "" {
		tzName = "UTC"
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return nil, err
	}
	sched, err := cronParser.Parse(expr)
	if err != nil {
		return nil, err
	}
	nxt := sched.Next(from.In(loc)).UTC()
	return &nxt, nil
}

// Start 恢复未下发的队列，并定期核对执行结果。
func (s *Scheduler) Start(ctx context.Context) {
	queued, staleAlertIDs, err := s.meta.RecoverTaskRuns()
	if err != nil {
		log.Printf("[scheduler] recover task runs: %v", err)
	}
	s.startQueue(ctx, queued, staleAlertIDs)

	// O-03 周期对账：对近期处于 outcome_unknown/interrupted/link_lost 且目标在线的未结案 Run 每 3s 自动补查 MsgExecQuery
	recTk := time.NewTicker(3 * time.Second)
	go func() {
		defer recTk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-recTk.C:
				s.ReconcilePendingRuns(ctx)
			}
		}
	}()
}

func (s *Scheduler) startQueue(ctx context.Context, queued, staleAlertIDs []string) {
	reconnectUntil := time.Now().Add(defaultStaleAlertGrace)
	queued = s.resumeQueued(queued, reconnectUntil)
	if len(queued) == 0 && !model.AutomationEnabled() {
		return
	}
	tk := time.NewTicker(1 * time.Second)
	go func() {
		defer tk.Stop()
		for len(queued) > 0 || model.AutomationEnabled() {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				if len(queued) != 0 {
					queued = s.resumeQueued(queued, reconnectUntil)
				}
			}
		}
	}()
}

// 任务不能绕过执行前置校验，即便步骤设置为失败后继续。
func mustStopRun(err error) bool {
	return errors.Is(err, errAttemptStart)
}

// launchLocked 接管独立快照和运行副本，调用方持有 s.mu，返回给 API 的对象不与执行协程共享写入。
func (s *Scheduler) launchLocked(task *model.Task, run model.TaskRun) {
	runCtx, cancel := context.WithCancel(context.Background())
	s.cancels[run.ID] = cancel
	go s.executeRun(runCtx, task, &run)
}

func (s *Scheduler) EnqueueTask(ctx context.Context, task *model.Task, source, actor, idempotencyKey string, scheduledFor *time.Time) (*model.TaskRun, error) {
	return s.enqueueTask(task, source, actor, idempotencyKey, scheduledFor, nil)
}

func (s *Scheduler) enqueueTask(task *model.Task, source, actor, key string, scheduledFor, nextRunAt *time.Time) (*model.TaskRun, error) {
	if task == nil {
		return nil, errors.New("task is required")
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return nil, err
	}
	// 步骤含嵌套 slice/map，执行与落盘使用同一份冻结内容。
	var snap model.Task
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, err
	}
	NormalizeStepTargets(&snap)
	raw, err = json.Marshal(&snap)
	if err != nil {
		return nil, err
	}
	run := &model.TaskRun{
		TaskID: snap.ID, TaskRevision: snap.Revision, Name: snap.Name,
		Source: source, Actor: actor, Status: model.RunQueued,
		SnapshotJSON: string(raw), IdempotencyKey: key, ScheduledFor: scheduledFor,
	}
	if !model.AutomationEnabled() && !isImmediateSnapshot(&snap, run) {
		return nil, errors.New("only immediate commands and transfers can be dispatched")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if key != "" {
		if existing, err := s.meta.FindRunByIdempotencyKey(key); !errors.Is(err, storage.ErrNotFound) {
			if err == nil && (existing.Actor != actor || existing.Source != source || existing.TaskID != snap.ID) {
				return nil, storage.ErrDuplicateRun
			}
			return existing, err
		}
	}
	if err = s.persistRun(&snap, run, nextRunAt); err != nil {
		if errors.Is(err, storage.ErrDuplicateRun) && key != "" {
			if existing, ferr := s.meta.FindRunByIdempotencyKey(key); ferr == nil && existing.Actor == actor && existing.Source == source && existing.TaskID == snap.ID {
				return existing, nil
			}
		}
		return nil, err
	}
	s.launchLocked(&snap, *run)
	return run, nil
}

func (s *Scheduler) persistRun(snap *model.Task, run *model.TaskRun, nextRunAt *time.Time) error {
	return s.meta.CreateTaskRun(run)
}

// RedispatchFromRun 读取历史 TaskRun 的 SnapshotJSON 还原原始任务步骤并发起真快照重跑（Wave 3）。
func (s *Scheduler) RedispatchFromRun(ctx context.Context, runID, actor, idemKey string) (*model.TaskRun, error) {
	oldRun, err := s.meta.GetTaskRun(runID)
	if err != nil {
		return nil, err
	}
	var snap model.Task
	if oldRun.SnapshotJSON != "" {
		if err := decodeRunSnapshot(oldRun.SnapshotJSON, &snap); err != nil {
			return nil, fmt.Errorf("invalid run snapshot_json: %w", err)
		}
	} else {
		return nil, errors.New("run has no snapshot to redispatch")
	}
	if len(snap.Steps) == 0 {
		return nil, errors.New("snapshot contains no executable steps")
	}
	if !model.AutomationEnabled() && !isImmediateSnapshot(&snap, oldRun) {
		return nil, errors.New("only immediate commands and transfers can be redispatched")
	}
	if snap.Name == "" {
		snap.Name = oldRun.Name
	}
	return s.EnqueueTask(ctx, &snap, "manual", actor, idemKey, nil)
}

// CancelRun 取消排队或运行中的任务实例。
func (s *Scheduler) CancelRun(runID string) error {
	if err := s.meta.RequestCancelRun(runID); err != nil {
		return err
	}
	s.mu.Lock()
	cancel, ok := s.cancels[runID]
	s.mu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
	return nil
}

// ExecAdhoc 立即在单台主机上执行一次性临时 Shell/Python 命令（使用独立并发槽，完整记录到 task_runs/step_attempts）。
func (s *Scheduler) ExecAdhoc(ctx context.Context, hostID string, kind model.StepKind, script, runAsUser string, timeoutSec int, actor, idemKey string) (*model.TaskRun, error) {
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	draft := &model.Task{
		Name:         "即时执行 · " + string(kind),
		ScheduleType: model.ScheduleOnce,
		Steps: []model.TaskStep{
			{
				Name:         "执行脚本",
				Kind:         kind,
				HostIDs:      []string{hostID},
				Script:       script,
				RunAsUser:    runAsUser,
				TimeoutSec:   timeoutSec,
				SuccessCodes: []int{0},
			},
		},
	}
	return s.EnqueueTask(ctx, draft, "adhoc", actor, idemKey, nil)
}

func (s *Scheduler) isRunActiveInMemory(runID string) bool {
	s.mu.Lock()
	_, active := s.cancels[runID]
	s.mu.Unlock()
	return active
}

func (s *Scheduler) isReconcilableRun(runID string, st model.RunStatus) bool {
	if isReconcilableRunStatus(st) {
		return true
	}
	// 数据库仍为 running 但内存中执行协程早已退出（例如结束写库时遭遇瞬时 SQLITE_BUSY）：允许进程内自动补收
	return st == model.RunRunning && !s.isRunActiveInMemory(runID)
}

// ReconcileRun 对单个运行先尝试向在线 Agent 查询补收；若 manualResolve=true 则按指定终态人工结案。
func (s *Scheduler) ReconcileRun(ctx context.Context, runID, resolution, actor string) (*model.TaskRun, error) {
	switch resolution {
	case "", string(model.RunSuccess), string(model.RunFailed), string(model.RunCancelled):
	case "succeeded":
		resolution = string(model.RunSuccess)
	default:
		return nil, errors.New("无效的对账结论，请选择 success、failed 或 cancelled")
	}
	return s.reconcileSingleRun(ctx, runID, "", resolution != "", resolution, actor)
}

func isReconcilableRunStatus(st model.RunStatus) bool {
	return st == model.RunOutcomeUnknown || st == model.RunInterrupted || st == model.RunLinkLost
}

func (s *Scheduler) reconcileSingleRun(ctx context.Context, runID, filterHostID string, allowManual bool, resolution, actor string) (*model.TaskRun, error) {
	s.FlushAllAttemptOutputs()
	run, err := s.meta.GetTaskRun(runID)
	if err != nil {
		return nil, err
	}
	if !s.isReconcilableRun(runID, run.Status) {
		return run, nil
	}

	var snap model.Task
	_ = json.Unmarshal([]byte(run.SnapshotJSON), &snap)
	NormalizeStepTargets(&snap)

	// 阶段 1（无锁远端查询）：避免远端慢查询阻塞并发的人工结案；查询结果先暂存在内存，待持 runID 锁复验状态后再决定是否落库
	type txQueryHit struct {
		att       model.StepAttempt
		txID      string
		routeMode model.TransferRouteMode
		relayName string
		linkSum   string
		receipt   protocol.TransferReceiptMsg
	}
	type execQueryHit struct {
		att  model.StepAttempt
		resp protocol.ExecQueryRespMsg
	}
	var txHits []txQueryHit
	var execHits []execQueryHit

	for _, att := range run.Attempts {
		if !isPendingAttemptStatus(att.Status) {
			continue
		}
		if filterHostID != "" && att.HostID != filterHostID {
			continue
		}
		if s.gw != nil && s.gw.IsOnline(att.HostID) {
			isTransferStep := att.StepIndex >= 0 && att.StepIndex < len(snap.Steps) && snap.Steps[att.StepIndex].Kind == model.StepTransfer
			if isTransferStep {
				txID := fmt.Sprintf("tx_%s_%d", run.ID, att.StepIndex)
				qResp, qerr := s.gw.SendTransferQuery(ctx, att.HostID, txID)
				if qerr == nil && qResp.Status == "committed" && qResp.Receipt != nil && qResp.Receipt.OK {
					st := snap.Steps[att.StepIndex]
					routeMode := st.RouteMode
					if routeMode == "" {
						routeMode = model.TransferViaControl
					}
					var prevProg model.TransferProgress
					if att.ProgressJSON != "" {
						_ = json.Unmarshal([]byte(att.ProgressJSON), &prevProg)
					}
					if prevProg.RouteMode != "" {
						routeMode = model.TransferRouteMode(prevProg.RouteMode)
					}
					txHits = append(txHits, txQueryHit{
						att: att, txID: txID, routeMode: routeMode,
						relayName: prevProg.RelayHostName, linkSum: prevProg.LinkSummary,
						receipt: *qResp.Receipt,
					})
				}
				continue
			}

			resp, qerr := s.gw.SendExecQuery(ctx, att.HostID, run.ID, att.ID)
			if qerr == nil && (resp.Status == "finished" || resp.Status == "done") && resp.Result != nil && !resp.Result.CleanupPending {
				execHits = append(execHits, execQueryHit{att: att, resp: resp})
			}
		}
	}

	// 阶段 2（按 runID 串行加锁复验与落库）：严防迟到的自动对账覆盖已返回成功的人工结案，或与并发对账发生撕裂（P1）
	unlock := s.lockReconcileRun(runID)
	defer unlock()

	curRun, err := s.meta.GetTaskRun(runID)
	if err != nil {
		return nil, err
	}
	if !s.isReconcilableRun(runID, curRun.Status) {
		if len(txHits) > 0 || len(execHits) > 0 {
			s.meta.WriteAudit("scheduler", "local", "run.reconcile.late_ignored", runID,
				fmt.Sprintf("late remote receipt ignored because run already finalized as %s (txHits=%d execHits=%d)", curRun.Status, len(txHits), len(execHits)), "ok")
		}
		return curRun, nil
	}

	curAttStatus := make(map[int64]model.RunStatus, len(curRun.Attempts))
	for _, a := range curRun.Attempts {
		curAttStatus[a.ID] = a.Status
	}

	for _, hit := range txHits {
		if !isPendingAttemptStatus(curAttStatus[hit.att.ID]) {
			continue
		}
		if err := s.finalizeTransferSuccess(hit.att.ID, hit.att.HostID, run.ID, hit.txID, hit.routeMode, hit.relayName, hit.linkSum, hit.receipt); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				// 目标 Run/attempt 已在并发历史清理中被删除，干净中止不再写回 TaskRun 或广播
				return nil, storage.ErrNotFound
			}
			return nil, err
		}
	}
	for _, hit := range execHits {
		if !isPendingAttemptStatus(curAttStatus[hit.att.ID]) {
			continue
		}
		if hit.resp.Stdout != "" && (hit.att.Stdout == "" || len(hit.resp.Stdout) > len(hit.att.Stdout) || !strings.Contains(hit.att.Stdout, hit.resp.Stdout)) {
			if err := s.meta.SetAttemptStdout(hit.att.ID, hit.resp.Stdout); err != nil {
				return nil, err
			}
		}
		if hit.resp.Stderr != "" && !strings.Contains(hit.att.Stderr, hit.resp.Stderr) {
			if err := s.meta.AppendAttemptOutput(hit.att.ID, "stderr", hit.resp.Stderr, 512*1024); err != nil {
				return nil, err
			}
		}
		ec := hit.resp.Result.ExitCode
		okCode := isSuccessCode(snap, hit.att.StepIndex, ec)
		attSt := model.RunFailed
		if !hit.resp.Result.TimedOut && !hit.resp.Result.Cancelled && hit.resp.Result.Error == "" && okCode {
			attSt = model.RunSuccess
		} else if hit.resp.Result.Cancelled {
			attSt = model.RunCancelled
		}
		if err := s.meta.FinishStepAttempt(hit.att.ID, attSt, &ec, hit.resp.Result.TimedOut, hit.resp.Result.Truncated, ""); err != nil {
			return nil, err
		}
	}

	// 每轮自动对账均按最新持久化快照与全部 attempts 判断 Run 汇总状态（即使进程重启前 attempt 已落盘终态也能收敛），
	// 仅在状态或原因发生变化时调用 ResolveTaskRunStatus 写库并传播错误，同步覆盖/清空陈旧 error（P0/P1）。
	freshRun, ferr := s.meta.GetTaskRun(runID)
	if ferr != nil {
		return nil, ferr
	}
	now := time.Now().UTC()
	if len(freshRun.Attempts) > 0 {
		finalSt, errMsg, stillUnknown := summarizeReconciledRun(snap, freshRun.Attempts)
		if !stillUnknown && (finalSt != freshRun.Status || errMsg != freshRun.Error) {
			var finAt *time.Time
			if finalSt == model.RunSuccess || finalSt == model.RunFailed || finalSt == model.RunCancelled {
				finAt = &now
			}
			if err := s.meta.ResolveTaskRunStatus(runID, finalSt, finAt, errMsg); err != nil {
				return nil, err
			}
			resolved, rerr := s.meta.GetTaskRun(runID)
			return resolved, rerr
		}
		if !stillUnknown && !allowManual {
			return freshRun, nil
		}
	}

	if allowManual {
		targetStatus := model.RunStatus(resolution)
		note := fmt.Sprintf("manually reconciled as %s by %s", targetStatus, actor)
		if err := s.meta.ManualResolveTaskRun(runID, targetStatus, now, note); err != nil {
			return nil, err
		}
		return s.meta.GetTaskRun(runID)
	}

	return freshRun, nil
}

func isPendingAttemptStatus(st model.RunStatus) bool {
	return st == model.RunOutcomeUnknown || st == model.RunInterrupted || st == model.RunLinkLost || st == model.RunRunning
}

// summarizeReconciledRun 基于任务快照与全部历史 attempt 计算整项 Run 的真实汇总状态：
// 1. 按 (step_index, host_id) 只取 AttemptNum（同号取 ID）最大的最终有效 attempt，避免被已成功重试覆盖的旧失败污染结果；
// 2. 逐步骤对照 snap.Steps 核验覆盖度：若前序步骤均已成功但仍有后续步骤尚未执行，返回 RunInterrupted（绝不判 RunSuccess）。
func summarizeReconciledRun(snap model.Task, attempts []model.StepAttempt) (finalStatus model.RunStatus, errMsg string, stillUnknown bool) {
	type stepHostKey struct {
		stepIdx int
		hostID  string
	}
	latest := make(map[stepHostKey]model.StepAttempt)
	byStep := make(map[int][]model.StepAttempt)

	for _, att := range attempts {
		k := stepHostKey{stepIdx: att.StepIndex, hostID: att.HostID}
		prev, ok := latest[k]
		if !ok || att.AttemptNum > prev.AttemptNum || (att.AttemptNum == prev.AttemptNum && att.ID > prev.ID) {
			latest[k] = att
		}
	}
	for _, att := range latest {
		if isPendingAttemptStatus(att.Status) {
			return model.RunOutcomeUnknown, "", true
		}
		byStep[att.StepIndex] = append(byStep[att.StepIndex], att)
	}

	if len(snap.Steps) == 0 {
		hasFailed := false
		hasCancelled := false
		for _, att := range latest {
			if att.Status == model.RunFailed {
				hasFailed = true
			} else if att.Status == model.RunCancelled {
				hasCancelled = true
			}
		}
		if hasCancelled {
			return model.RunCancelled, "reconciled: cancelled", false
		}
		if hasFailed {
			return model.RunFailed, "reconciled: one or more steps failed", false
		}
		return model.RunSuccess, "", false
	}

	hasBlockingFailure := false
	hasAnyStepFailure := false
	hasCancelled := false
	for idx, st := range snap.Steps {
		stepAtts := byStep[idx]
		var expectedHosts []string
		if st.Kind == model.StepTransfer {
			if st.DestinationHostID != "" {
				expectedHosts = []string{st.DestinationHostID}
			}
		} else {
			expectedHosts = st.HostIDs
		}

		missingAny := len(stepAtts) == 0
		if !missingAny && len(expectedHosts) > 0 {
			for _, hid := range expectedHosts {
				if _, ok := latest[stepHostKey{stepIdx: idx, hostID: hid}]; !ok {
					missingAny = true
					break
				}
			}
		}

		if missingAny {
			if hasBlockingFailure {
				return model.RunFailed, "reconciled: earlier step failed", false
			}
			if hasCancelled {
				return model.RunCancelled, "reconciled: cancelled before remaining steps", false
			}
			name := st.Name
			if name == "" {
				name = fmt.Sprintf("step-%d", idx+1)
			}
			return model.RunInterrupted, fmt.Sprintf("reconciled: prior steps finished, but step #%d (%s) has not been executed", idx+1, name), false
		}

		stepFailed := false
		for _, att := range stepAtts {
			if att.Status == model.RunCancelled {
				hasCancelled = true
			} else if att.Status == model.RunFailed {
				stepFailed = true
			}
		}
		if stepFailed {
			hasAnyStepFailure = true
			if !st.ContinueOnError {
				hasBlockingFailure = true
			}
		}
	}

	if hasCancelled {
		return model.RunCancelled, "reconciled: cancelled", false
	}
	// 与 executeRun 正常执行路径保持同一套终态语义：ContinueOnError 仅允许继续执行后续步骤，整项 Run 仍保留已发生的最终步骤失败
	if hasAnyStepFailure {
		return model.RunFailed, "reconciled: one or more steps failed", false
	}
	return model.RunSuccess, "", false
}

func isSuccessCode(task model.Task, stepIdx, exitCode int) bool {
	if stepIdx >= 0 && stepIdx < len(task.Steps) && len(task.Steps[stepIdx].SuccessCodes) > 0 {
		for _, sc := range task.Steps[stepIdx].SuccessCodes {
			if sc == exitCode {
				return true
			}
		}
		return false
	}
	return exitCode == 0
}

func (s *Scheduler) slotForRun(task *model.Task, run *model.TaskRun) chan struct{} {
	if run.Source == "adhoc" || run.Source == "mcp" {
		hasTransfer := false
		for _, st := range task.Steps {
			if st.Kind == model.StepTransfer {
				hasTransfer = true
				break
			}
		}
		if !hasTransfer {
			return s.adhocSem
		}
	}
	return s.sem
}

func (s *Scheduler) executeRun(ctx context.Context, task *model.Task, run *model.TaskRun) {
	defer func() {
		s.mu.Lock()
		if cancel := s.cancels[run.ID]; cancel != nil {
			cancel()
			delete(s.cancels, run.ID)
		}
		s.mu.Unlock()
	}()

	slot := s.slotForRun(task, run)
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		s.finishQueued(run.ID, model.RunCancelled, "cancelled while queued")
		return
	}
	started, err := s.meta.StartQueuedRun(run.ID, time.Now().UTC())
	if err != nil {
		log.Printf("[scheduler] start queued run %s: %v", run.ID, err)
		s.finishQueued(run.ID, model.RunInterrupted, "unable to persist start; not dispatched")
		return
	}
	if !started {
		s.finishQueued(run.ID, model.RunCancelled, "cancelled or schedule changed while queued")
		return
	}

	steps := task.Steps
	overallFailed := false
	outcomeUnknown := false
	var lastErr string

	for idx, step := range steps {
		if ctx.Err() != nil {
			overallFailed = true
			lastErr = "cancelled"
			break
		}
		var stepErr error
		if step.Kind == model.StepTransfer {
			stepErr = s.runTransferStep(ctx, task, run.ID, idx, step)
		} else {
			stepErr = s.runScriptStep(ctx, task, run.ID, idx, step)
		}
		if stepErr != nil {
			lastErr = stepErr.Error()
			if errors.Is(stepErr, errOutcomeUnknown) {
				outcomeUnknown = true
				break
			}
			overallFailed = true
			if !step.ContinueOnError || mustStopRun(stepErr) {
				break
			}
		}
	}

	end := time.Now().UTC()
	finalStatus := model.RunSuccess
	if outcomeUnknown {
		finalStatus = model.RunOutcomeUnknown
	} else if ctx.Err() != nil {
		finalStatus = model.RunCancelled
	} else if overallFailed {
		finalStatus = model.RunFailed
	}
	run.Status = finalStatus
	run.Error = lastErr
	run.EndedAt = &end
	if err := s.meta.FinishTaskRun(run.ID, model.RunRunning, finalStatus, end, lastErr); err != nil {
		log.Printf("[scheduler] persist run %s final status %s failed: %v (will recover on next reconcile)", run.ID, finalStatus, err)
		if finalStatus != model.RunOutcomeUnknown {
			// 终态写入失败后只能补收已执行步骤，不能重发。
			if markErr := s.meta.FinishTaskRun(run.ID, model.RunRunning, model.RunOutcomeUnknown, end, "final status not persisted; awaiting reconciliation"); markErr != nil {
				log.Printf("[scheduler] mark run %s pending reconciliation: %v", run.ID, markErr)
			}
		}
		return
	}

}

// 步骤终态是继续执行和重试的必要条件。写入或提交失败时保留原 attempt
// 供后台核对，即使设置了 ContinueOnError 或 Idempotent 也不能再次下发。
func (s *Scheduler) finishAttempt(id int64, status model.RunStatus, code *int, timedOut, truncated bool) error {
	if err := s.meta.FinishStepAttempt(id, status, code, timedOut, truncated, ""); err != nil {
		return fmt.Errorf("%w: persist attempt %d as %s: %w", errOutcomeUnknown, id, status, err)
	}
	return nil
}

func (s *Scheduler) runScriptStep(ctx context.Context, task *model.Task, runID string, stepIdx int, step model.TaskStep) error {
	if len(step.HostIDs) == 0 {
		return errors.New("step has no target hosts")
	}
	timeout := step.TimeoutSec
	if timeout <= 0 {
		timeout = 300
	}
	successCodes := step.SuccessCodes
	if len(successCodes) == 0 {
		successCodes = []int{0}
	}
	retryDelay := step.RetryDelaySec
	if retryDelay <= 0 {
		retryDelay = 10
	}

	retries := step.Retries
	if retries < 0 {
		retries = 0
	}
	if retries > 10 {
		retries = 10
	}

	var wg sync.WaitGroup
	errCh := make(chan error, len(step.HostIDs))

	for _, hid := range step.HostIDs {
		wg.Add(1)
		go func(hostID string) {
			defer wg.Done()
			hostName := hostID
			if h, err := s.meta.GetHost(hostID); err == nil {
				hostName = h.Name
			}

			var hostErr error
			for attempt := 1; attempt <= retries+1; attempt++ {
				if ctx.Err() != nil {
					errCh <- errors.New("cancelled")
					return
				}
				att := &model.StepAttempt{
					RunID:      runID,
					StepIndex:  stepIdx,
					StepName:   step.Name,
					HostID:     hostID,
					HostName:   hostName,
					AttemptNum: attempt,
					Status:     model.RunRunning,
				}
				attID, err := s.meta.CreateStepAttempt(att)
				if err != nil {
					errCh <- fmt.Errorf("%w: %w", errAttemptStart, err)
					return
				}
				if s.gw == nil {
					ec := -1
					errCh <- errors.Join(errors.New("agent gateway unavailable"), s.finishAttempt(attID, model.RunFailed, &ec, false, false))
					return
				}
				outBuf := s.openAttemptOutputBuffer(attID, 512*1024)
				res, execErr := s.gw.ExecOnHost(ctx, hostID, protocol.ExecReqMsg{
					RunID:       runID,
					AttemptID:   attID,
					Kind:        step.Kind,
					Script:      step.Script,
					RunAsUser:   step.RunAsUser,
					WorkDir:     step.WorkDir,
					TimeoutSec:  timeout,
					Env:         step.Env,
					MaxOutBytes: 512 * 1024,
				}, func(stream, data string) {
					outBuf.Append(stream, data)
				})

				ec := res.ExitCode
				okCode := false
				for _, sc := range successCodes {
					if sc == ec {
						okCode = true
						break
					}
				}
				// 发出取消不代表对端已停。断链或进程组清理未完成时，只补查原运行。
				lost := execErr != nil && res.Error != "agent offline"
				st := model.RunFailed
				switch {
				case res.CleanupPending || lost && (!task.Idempotent || ctx.Err() != nil || attempt > retries):
					st = model.RunOutcomeUnknown
				case lost:
					st = model.RunLinkLost
				case res.Cancelled:
					st = model.RunCancelled
				case execErr == nil && !res.TimedOut && res.Error == "" && okCode:
					st = model.RunSuccess
				}
				if res.Error != "" {
					outBuf.Append("stderr", "\n[hostmoon] "+res.Error+"\n")
				}
				if err := s.closeAttemptOutputBuffer(attID, outBuf); err != nil {
					errCh <- err
					return
				}
				if err := s.finishAttempt(attID, st, &ec, res.TimedOut, res.Truncated); err != nil {
					errCh <- err
					return
				}
				switch st {
				case model.RunSuccess:
					return
				case model.RunOutcomeUnknown:
					errCh <- fmt.Errorf("%w (host=%s): %s", errOutcomeUnknown, hostName, res.Error)
					return
				case model.RunCancelled:
					errCh <- errors.New("cancelled")
					return
				}
				hostErr = fmt.Errorf("host %s exit=%d err=%s", hostName, ec, res.Error)

				if attempt <= retries && ctx.Err() == nil {
					wait := computeBackoffDelay(retryDelay, attempt, time.Hour)
					select {
					case <-time.After(wait):
					case <-ctx.Done():
						if lost {
							errCh <- errOutcomeUnknown
						} else {
							errCh <- errors.New("cancelled")
						}
						return
					}
				}
			}
			if hostErr != nil {
				errCh <- hostErr
			}
		}(hid)
	}
	wg.Wait()
	close(errCh)
	var firstErr error
	for err := range errCh {
		if err != nil {
			if errors.Is(err, errOutcomeUnknown) {
				return err
			}
			if firstErr == nil || mustStopRun(err) {
				firstErr = err
			}
		}
	}
	return firstErr
}

// computeBackoffDelay 在左移前封顶移位次数与结果上限，避免大重试次数造成整数溢出。
func computeBackoffDelay(baseSec, attempt int, capDur time.Duration) time.Duration {
	if baseSec <= 0 {
		baseSec = 5
	}
	shift := attempt - 1
	if shift < 0 {
		shift = 0
	}
	if shift > 10 {
		shift = 10
	}
	wait := time.Duration(baseSec) * time.Second * time.Duration(1<<shift)
	if wait <= 0 || wait > capDur {
		return capDur
	}
	return wait
}

// isNonRetryableTransferError 判断传输失败是否属于不可通过换栈/重试恢复的语义、路径或安全错误。
func isNonRetryableTransferError(errText string) bool {
	low := strings.ToLower(strings.TrimSpace(errText))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"cancelled", "canceled", "context canceled",
		"x509:", "certificate", "peer identity", "host_id mismatch", "server name",
		"relay rejected", "invalid relay ticket", "missing relay", "missing control data ticket",
		"unsupported route mode", "tls config unavailable", "ticket", "signature",
		"unauthorized", "forbidden", "permission denied",
		"refusing to overwrite", "existing directory with file",
		"refusing to transfer symlink", "symlink unsupported", "symlink traversal blocked",
		"path traversal blocked", "contains traversal segment", "must be absolute",
		"destination path is empty", "contains nul byte", "invalid characters in rel_path",
		"no such file or directory", "is a directory", "not a directory",
		"no space left on device", "read-only file system", "file too large",
		"exceeds max_bytes", "exceeded max_bytes", "exceeds declared file size",
		"sha256", "disk size mismatch", "checksum", "digest mismatch",
		"拒绝用文件覆盖已有目录", "拒绝覆盖",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// isExplicitDialNetworkError 仅接收 Agent 通过正常回执（rpcErr == nil）返回的 rec.Error，
// 且仅当错误信息明确指向“向目标/中继端点发起 TCP 拨号失败”时返回 true。
// 严格排除已建连上的读写超时（read tcp / write tcp）、TLS 握手后错误、等待对端会合、通用 EOF 与控制流断连。
func isExplicitDialNetworkError(agentRecErr string) bool {
	low := strings.ToLower(strings.TrimSpace(agentRecErr))
	if low == "" {
		return false
	}
	if isNonRetryableTransferError(low) {
		return false
	}
	for _, excl := range []string{
		"read tcp", "write tcp", "read:", "write:",
		"tls handshake", "verify peer",
		"wait relay pair", "waiting for direct sender", "waiting for sender", "waiting for receiver",
		"relay pair timeout", "broken pipe", "connection reset by peer", "eof",
		"yamux", "control stream", "agent offline", "session shutdown",
	} {
		if strings.Contains(low, excl) {
			return false
		}
	}
	for _, kw := range []string{
		"dial tcp", "dial tcp4", "dial tcp6",
		"connect: connection refused", "connect: no route to host",
		"connect: network is unreachable", "connect: host is down",
		"connect: cannot assign requested address",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// runTransferStep 执行跨主机流式文件传输，支持固定 transfer_id 断点续传、丢 ACK 对账、
// G5 路由/中继身份锁定、取消同步屏障与基于明确失败证据的分段 Auto 换栈（5.4 / P0-5 / G5）。
func (s *Scheduler) runTransferStep(ctx context.Context, task *model.Task, runID string, stepIdx int, step model.TaskStep) error {
	if step.Retries < 0 || step.Retries > 10 {
		return fmt.Errorf("无效的重试次数 %d（允许范围 0..10）", step.Retries)
	}
	srcHost, err := s.meta.GetHost(step.SourceHostID)
	if err != nil {
		return fmt.Errorf("source host: %w", err)
	}
	dstHost, err := s.meta.GetHost(step.DestinationHostID)
	if err != nil {
		return fmt.Errorf("destination host: %w", err)
	}
	if s.gw == nil {
		return errors.New("agent gateway unavailable")
	}

	routeMode := step.RouteMode
	relayHostID := step.RelayHostID
	// G5：运行前一次性锁定源/目标/路由模式与获准中继身份，重试期间绝不切换中继、改直连或降级控制面
	rule, hasRule, ruleErr := s.meta.FindRelayRouteRuleChecked(step.SourceHostID, step.DestinationHostID)
	if ruleErr != nil {
		return fmt.Errorf("读取全局中继规则失败，已中止传输以防降级越权: %w", ruleErr)
	}
	if hasRule {
		if routeMode == model.TransferViaRelay && relayHostID != "" && relayHostID != rule.RelayHostID {
			return fmt.Errorf("路径 %s <-> %s 已在中继设置中绑定中继节点 %s，不允许叠加或指定其他中继", srcHost.Name, dstHost.Name, rule.RelayHostID)
		}
		if !isHostAuthorizedForTask(task, step, rule.RelayHostID) {
			return fmt.Errorf("全局中继规则引入了未授权的中继节点 %s，请重新确认传输授权", rule.RelayHostID)
		}
		routeMode = model.TransferViaRelay
		relayHostID = rule.RelayHostID
	}
	if routeMode == "" {
		routeMode = model.TransferViaControl
	}

	var (
		relayHost    *model.Host
		relayName    string
		relayID      string
		srcSegPolicy = model.TransferIPAuto
		dstSegPolicy = model.TransferIPAuto
		directPolicy = step.IPFamily
	)
	if routeMode == model.TransferViaRelay {
		if relayHostID == "" {
			return errors.New("via_relay requires relay_host_id")
		}
		rh, err := s.meta.GetHost(relayHostID)
		if err != nil {
			return fmt.Errorf("relay host: %w", err)
		}
		if !rh.Inbound.Enabled || !rh.Inbound.RelayCapable {
			return fmt.Errorf("host %s is not relay-capable", rh.Name)
		}
		relayHost = rh
		relayName = rh.Name
		relayID = rh.ID
		if hasRule && rule != nil {
			srcSegPolicy = rule.FamilyForHost(srcHost.ID)
			dstSegPolicy = rule.FamilyForHost(dstHost.ID)
		}
	}
	if routeMode == model.TransferDirect {
		pol, ok := model.NormalizeTransferIPFamily(model.TransferIPFamily(strings.ToLower(strings.TrimSpace(string(step.IPFamily)))))
		if !ok {
			return fmt.Errorf("无效的直连链路协议 %q（仅支持 auto / ipv4 / ipv6）", step.IPFamily)
		}
		directPolicy = pol
	}

	maxBytes := step.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 10 * 1024 * 1024 * 1024
	}
	timeout := time.Duration(step.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	retryDelay := step.RetryDelaySec
	if retryDelay <= 0 {
		retryDelay = 5
	}

	// 5.4：跨重试复用同一 transfer_id，支撑接收端断点续传与本地回执对账
	transferID := fmt.Sprintf("tx_%s_%d", runID, stepIdx)

	directAvoid := make(map[model.TransferIPFamily]bool)
	seg1Avoid := make(map[model.TransferIPFamily]bool)
	seg2Avoid := make(map[model.TransferIPFamily]bool)

	// 固定未失败健康段的上次决策结果：只有明确报拨号失败需换栈的那一段才会重选，避免监控波动误切健康段
	var (
		stickyDirect     *TransferLinkDecision
		stickySeg1       *TransferLinkDecision
		stickySeg2       *TransferLinkDecision
		lastErr          error
		lastLinkSummary  string
		ambiguousOutcome bool
		attemptsRun      int
	)
	coord, hasCoord := s.gw.(attemptTransferCoordinator)

	for attempt := 1; attempt <= step.Retries+1; attempt++ {
		if ctx.Err() != nil {
			return errors.New("cancelled")
		}
		attemptsRun++

		att := &model.StepAttempt{
			RunID:      runID,
			StepIndex:  stepIdx,
			StepName:   step.Name,
			HostID:     dstHost.ID,
			HostName:   fmt.Sprintf("%s -> %s", srcHost.Name, dstHost.Name),
			AttemptNum: attempt,
			Status:     model.RunRunning,
		}
		attID, err := s.meta.CreateStepAttempt(att)
		if err != nil {
			return fmt.Errorf("%w: %w", errAttemptStart, err)
		}

		// 重试前必须先对账：绝不在无法确认远端状态时以 resumeOffset=0 盲目重发（P0）
		var resumeOffset int64
		if attempt > 1 {
			qCtx, qCancel := context.WithTimeout(ctx, 10*time.Second)
			qResp, qErr := s.gw.SendTransferQuery(qCtx, dstHost.ID, transferID)
			qCancel()
			if qErr != nil {
				msg := fmt.Sprintf("重试前对账失败（无法确认远端是否已提交或仍在写入，已停止自动重发）: %v", qErr)
				_ = s.meta.AppendAttemptOutput(attID, "stderr", msg, 512*1024)
				ec := -1
				return errors.Join(fmt.Errorf("%w: %s", errOutcomeUnknown, msg), s.finishAttempt(attID, model.RunOutcomeUnknown, &ec, false, false))
			}
			if qResp.Status == "committed" && qResp.Receipt != nil && qResp.Receipt.OK {
				sum := lastLinkSummary
				if sum == "" {
					sum = string(routeMode)
				}
				if err := s.finalizeTransferSuccess(attID, dstHost.ID, runID, transferID, routeMode, relayName, sum, *qResp.Receipt); err != nil {
					return fmt.Errorf("%w: remote committed before retry but failed to persist receipt: %v", errOutcomeUnknown, err)
				}
				return nil
			}
			if qResp.Status == "partial" && qResp.Offset > 0 {
				resumeOffset = qResp.Offset
			}
		}

		// 端点决策：首轮按策略择优；重试时未失败健康段复用 sticky 上次选择，仅对明确拨号失败需换栈的段重选
		var (
			srcRelayAddr, dstRelayAddr, directAddr string
			linkSummary                            string
			directDec, seg1Dec, seg2Dec            TransferLinkDecision
		)
		if routeMode == model.TransferViaRelay {
			var selErr error
			if stickySeg1 != nil {
				seg1Dec = *stickySeg1
			} else {
				seg1Dec, selErr = s.SelectTransferLink(ctx, *srcHost, *relayHost, srcSegPolicy, LinkSelectOptions{AvoidFamilies: seg1Avoid})
				if selErr != nil {
					msg := fmt.Sprintf("中继第一段（%s -> %s）链路决策失败: %v", srcHost.Name, relayHost.Name, selErr)
					_ = s.meta.AppendAttemptOutput(attID, "stderr", msg, 512*1024)
					ec := 1
					return errors.Join(errors.New(msg), s.finishAttempt(attID, model.RunFailed, &ec, false, false))
				}
				cp := seg1Dec
				stickySeg1 = &cp
			}
			if stickySeg2 != nil {
				seg2Dec = *stickySeg2
			} else {
				seg2Dec, selErr = s.SelectTransferLink(ctx, *dstHost, *relayHost, dstSegPolicy, LinkSelectOptions{AvoidFamilies: seg2Avoid})
				if selErr != nil {
					msg := fmt.Sprintf("中继第二段（%s -> %s）链路决策失败: %v", dstHost.Name, relayHost.Name, selErr)
					_ = s.meta.AppendAttemptOutput(attID, "stderr", msg, 512*1024)
					ec := 1
					return errors.Join(errors.New(msg), s.finishAttempt(attID, model.RunFailed, &ec, false, false))
				}
				cp := seg2Dec
				stickySeg2 = &cp
			}
			srcRelayAddr = seg1Dec.Addr
			dstRelayAddr = seg2Dec.Addr
			linkSummary = fmt.Sprintf("经 %s · 源↔中继[%s] · 中继↔目标[%s]", relayHost.Name, seg1Dec.Summary(), seg2Dec.Summary())
		} else if routeMode == model.TransferDirect {
			var selErr error
			if stickyDirect != nil {
				directDec = *stickyDirect
			} else {
				directDec, selErr = s.SelectTransferLink(ctx, *srcHost, *dstHost, directPolicy, LinkSelectOptions{AvoidFamilies: directAvoid})
				if selErr != nil {
					msg := fmt.Sprintf("直连链路决策失败: %v", selErr)
					_ = s.meta.AppendAttemptOutput(attID, "stderr", msg, 512*1024)
					ec := 1
					return errors.Join(errors.New(msg), s.finishAttempt(attID, model.RunFailed, &ec, false, false))
				}
				cp := directDec
				stickyDirect = &cp
			}
			directAddr = directDec.Addr
			linkSummary = fmt.Sprintf("直连 · %s", directDec.Summary())
		} else {
			linkSummary = "经控制面转发"
		}
		lastLinkSummary = linkSummary
		step.RouteMode, step.RelayHostID = routeMode, relayID

		// 签发发送端与接收端本次会合票据（SessionID 附加 attempt 防旧残余连接碰撞）
		sessionID := fmt.Sprintf("%s_a%d", transferID, attempt)
		exp := time.Now().UTC().Add(timeout + 5*time.Minute).Unix()
		var srcSigned, dstSigned *protocol.SignedRelayTicket
		if routeMode == model.TransferViaControl || routeMode == model.TransferViaRelay {
			p1, sig1, pqSig1, err := s.auth.SignTicketPayloadWithPQ(protocol.RelayTicket{
				SessionID: sessionID, Purpose: "transfer", Role: "initiator",
				SrcHostID: srcHost.ID, DstHostID: dstHost.ID, RelayID: relayID, MaxBytes: maxBytes, ExpiresAt: exp,
			})
			if err != nil {
				ec := 1
				return errors.Join(err, s.finishAttempt(attID, model.RunFailed, &ec, false, false))
			}
			p2, sig2, pqSig2, err := s.auth.SignTicketPayloadWithPQ(protocol.RelayTicket{
				SessionID: sessionID, Purpose: "transfer", Role: "responder",
				SrcHostID: srcHost.ID, DstHostID: dstHost.ID, RelayID: relayID, MaxBytes: maxBytes, ExpiresAt: exp,
			})
			if err != nil {
				ec := 1
				return errors.Join(err, s.finishAttempt(attID, model.RunFailed, &ec, false, false))
			}
			srcSigned = &protocol.SignedRelayTicket{Payload: p1, SigB64: sig1, PQSigB64: pqSig1}
			dstSigned = &protocol.SignedRelayTicket{Payload: p2, SigB64: sig2, PQSigB64: pqSig2}
		}

		if hasCoord {
			coord.RegisterAttemptTransfer(attID, attempt, runID, transferID, dstHost.ID, string(routeMode), relayName, linkSummary)
		}
		progBytes, _ := json.Marshal(model.TransferProgress{
			Type: "transfer_progress", TransferID: transferID, RouteMode: string(routeMode),
			RelayHostName: relayName, LinkSummary: linkSummary, Phase: "connecting", BytesDone: resumeOffset,
		})
		_ = s.meta.SetAttemptStdout(attID, string(progBytes))
		_ = s.meta.UpdateStepAttemptProgress(attID, string(progBytes))

		txCtx, cancel := context.WithTimeout(ctx, timeout)
		// 显式 MsgTransferCancel 统一由调度器发送并同步等待发送退出；若触发过取消/超时，因旧 Agent 无法确认消费时机，不再复用 transfer_id 自动重试
		cancelDone := make(chan struct{})
		cancelExited := make(chan struct{})
		var cancelSent atomic.Bool
		go func() {
			defer close(cancelExited)
			select {
			case <-txCtx.Done():
				cancelSent.Store(true)
				reason := "cancelled"
				if errors.Is(txCtx.Err(), context.DeadlineExceeded) {
					reason = "timeout"
				}
				_ = s.gw.SendTransferCancel(srcHost.ID, transferID, runID, reason)
				_ = s.gw.SendTransferCancel(dstHost.ID, transferID, runID, reason)
			case <-cancelDone:
			}
		}()

		type txRes struct {
			rec protocol.TransferReceiptMsg
			err error
		}
		srcCh := make(chan txRes, 1)
		dstCh := make(chan txRes, 1)

		go func() {
			r, e := s.gw.TriggerTransferOnHost(txCtx, dstHost.ID, protocol.TransferInitMsg{
				TransferID:        transferID,
				RunID:             runID,
				AttemptID:         attID,
				Role:              "receiver",
				RouteMode:         routeMode,
				SourceHostID:      srcHost.ID,
				DestinationHostID: dstHost.ID,
				RelayAddr:         dstRelayAddr,
				RelayTicket:       dstSigned,
				Path:              step.DestinationPath,
				MaxBytes:          maxBytes,
				ResumeOffset:      resumeOffset,
				Compress:          step.Compress,
				ChunkSize:         256 * 1024,
			})
			dstCh <- txRes{r, e}
		}()
		time.Sleep(100 * time.Millisecond)
		go func() {
			r, e := s.gw.TriggerTransferOnHost(txCtx, srcHost.ID, protocol.TransferInitMsg{
				TransferID:        transferID,
				RunID:             runID,
				AttemptID:         attID,
				Role:              "sender",
				RouteMode:         routeMode,
				DestinationHostID: dstHost.ID,
				RelayAddr:         srcRelayAddr,
				RelayTicket:       srcSigned,
				DirectAddr:        directAddr,
				Path:              step.SourcePath,
				MaxBytes:          maxBytes,
				ResumeOffset:      resumeOffset,
				Compress:          step.Compress,
				ChunkSize:         256 * 1024,
			})
			srcCh <- txRes{r, e}
		}()

		srcOut := <-srcCh
		dstOut := <-dstCh
		txTimedOut := errors.Is(txCtx.Err(), context.DeadlineExceeded)
		close(cancelDone)
		cancel()
		<-cancelExited
		if hasCoord {
			coord.UnregisterAttemptTransferMeta(attID)
		}

		if dstOut.err == nil && dstOut.rec.OK {
			if err := s.finalizeTransferSuccess(attID, dstHost.ID, runID, transferID, routeMode, relayName, linkSummary, dstOut.rec); err != nil {
				return fmt.Errorf("%w: transfer committed remotely but failed to persist receipt: %v", errOutcomeUnknown, err)
			}
			return nil
		}

		// 若因控制面网络抖动丢失最终 ACK，立刻发 MsgTransferQuery 对账：已 committed 则判成功绝不重传（红线 7）
		if ctx.Err() == nil && dstOut.err != nil {
			qCtx, qCancel := context.WithTimeout(ctx, 10*time.Second)
			qResp, qErr := s.gw.SendTransferQuery(qCtx, dstHost.ID, transferID)
			qCancel()
			if qErr == nil && qResp.Status == "committed" && qResp.Receipt != nil && qResp.Receipt.OK {
				if err := s.finalizeTransferSuccess(attID, dstHost.ID, runID, transferID, routeMode, relayName, linkSummary, *qResp.Receipt); err != nil {
					return fmt.Errorf("%w: transfer committed (reconciled after ACK loss) but failed to persist receipt: %v", errOutcomeUnknown, err)
				}
				return nil
			}
		}

		// P0 / P1 防并发双写与迟到取消屏障：
		// 只有当两端控制流均完好（dstOut.err == nil && srcOut.err == nil，证明两端旧传输协程均已正常回执退出）
		// 且本轮未触发过超时/取消帧发送时，才允许安全进入下一次续传或换栈重试；
		// 否则因旧 Agent 的 QueryTransfer(partial/none) 不核验 activeTransfers 且取消按 transfer_id 生效，
		// 无法确认旧传输已退出或取消已消费，必须保留 outcome_unknown 并停止自动重发！
		controlLinkInterrupted := dstOut.err != nil || srcOut.err != nil
		cancelUnconfirmed := cancelSent.Load() || txTimedOut

		errMsg := fmt.Sprintf("link=%s; dst err=%v (%s); src err=%v (%s)", linkSummary, dstOut.err, dstOut.rec.Error, srcOut.err, srcOut.rec.Error)
		_ = s.meta.AppendAttemptOutput(attID, "stderr", errMsg, 512*1024)
		ec := 1
		attSt := model.RunFailed
		if ctx.Err() != nil {
			attSt = model.RunCancelled
		} else if controlLinkInterrupted {
			ambiguousOutcome = true
			attSt = model.RunOutcomeUnknown
			ec = -1
		}
		if err := s.finishAttempt(attID, attSt, &ec, txTimedOut, false); err != nil {
			return err
		}
		lastErr = errors.New(errMsg)

		// 控制流断开、触发过取消/超时、或命中不可恢复的语义/安全/路径错误：立即停止重试，绝不并发重发或误换栈
		if ctx.Err() != nil || controlLinkInterrupted || cancelUnconfirmed ||
			isNonRetryableTransferError(srcOut.rec.Error) || isNonRetryableTransferError(dstOut.rec.Error) {
			break
		}

		// 仅基于正常回执（rpcErr == nil && !rec.OK）中的明确拨号网络错误触发单段精准换栈，未失败段保持 sticky 不动
		if attempt <= step.Retries && ctx.Err() == nil {
			srcDialFailed := srcOut.err == nil && !srcOut.rec.OK && isExplicitDialNetworkError(srcOut.rec.Error)
			dstDialFailed := dstOut.err == nil && !dstOut.rec.OK && isExplicitDialNetworkError(dstOut.rec.Error)
			switch routeMode {
			case model.TransferDirect:
				if directPolicy == model.TransferIPAuto && directDec.HasAlternate && srcDialFailed {
					directAvoid[directDec.Family] = true
					stickyDirect = nil
				}
			case model.TransferViaRelay:
				if srcSegPolicy == model.TransferIPAuto && seg1Dec.HasAlternate && srcDialFailed {
					seg1Avoid[seg1Dec.Family] = true
					stickySeg1 = nil
				}
				if dstSegPolicy == model.TransferIPAuto && seg2Dec.HasAlternate && dstDialFailed {
					seg2Avoid[seg2Dec.Family] = true
					stickySeg2 = nil
				}
			}

			wait := computeBackoffDelay(retryDelay, attempt, 10*time.Minute)
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return errors.New("cancelled")
			}
		}
	}
	if attemptsRun == 0 {
		return errors.New("transfer did not execute any attempt")
	}
	if ambiguousOutcome && lastErr != nil {
		return fmt.Errorf("%w: %v", errOutcomeUnknown, lastErr)
	}
	return lastErr
}

func (s *Scheduler) finalizeTransferSuccess(attID int64, hostID, runID, transferID string, routeMode model.TransferRouteMode, relayName, linkSummary string, rec protocol.TransferReceiptMsg) error {
	doneProg := model.TransferProgress{
		Type: "transfer_progress", TransferID: transferID, RouteMode: string(routeMode),
		RelayHostName: relayName, LinkSummary: linkSummary, Phase: "committed", FilesDone: rec.Files, TotalFiles: rec.Files,
		BytesDone: rec.Bytes, TotalBytes: rec.Bytes, Percent: 100, SHA256: rec.SHA256,
	}
	recJSON, _ := json.Marshal(rec)
	if coord, ok := s.gw.(attemptTransferCoordinator); ok {
		if err := coord.CommitAttemptTransfer(attID, hostID, transferID, runID, doneProg, string(recJSON)); err != nil {
			return err
		}
	} else {
		doneBytes, _ := json.Marshal(doneProg)
		if err := s.meta.FinalizeTransferAttemptSuccess(attID, string(doneBytes), string(recJSON)); err != nil {
			return err
		}
	}
	log.Printf("[scheduler] transfer %s committed (%d bytes via %s; %s)", transferID, rec.Bytes, routeMode, linkSummary)
	return nil
}

// isHostAuthorizedForTask 核验运行期全局中继规则引入的中继节点是否已在任务保存时获得授权（G5）。
func isHostAuthorizedForTask(task *model.Task, step model.TaskStep, hostID string) bool {
	if hostID == "" {
		return false
	}
	if step.RelayHostID == hostID {
		return true
	}
	if task == nil {
		return false
	}
	if len(task.AuthorizedHostIDs) > 0 {
		for _, id := range task.AuthorizedHostIDs {
			if id == hostID {
				return true
			}
		}
		return false
	}
	// 兼容旧任务（AuthorizedHostIDs 为空时仅允许任务既有步骤已包含的主机，绝不放行全新未授权中继）
	for _, st := range task.Steps {
		if st.SourceHostID == hostID || st.DestinationHostID == hostID || st.RelayHostID == hostID {
			return true
		}
		for _, id := range st.HostIDs {
			if id == hostID {
				return true
			}
		}
	}
	return false
}
