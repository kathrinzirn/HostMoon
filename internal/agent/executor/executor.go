package executor

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"hostmoon/internal/agent/lifecycle"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

const (
	execLedgerRetention     = 24 * time.Hour
	receiptLedgerRetention  = 7 * 24 * time.Hour
	lowMemThresholdBytes    = 280 * 1024 * 1024 // <= ~256 MiB 主机自动限并发传输为 1
	defaultSyncEveryBytes   = 64 * 1024 * 1024  // 每 64 MiB fsync 一次并刷新 .hmstate
	defaultProgressInterval = 2 * time.Second
)

type runningExec struct {
	cancel context.CancelFunc
}

type activeTransfer struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	conn   net.Conn
	closed bool
}

func (a *activeTransfer) setConn(c net.Conn) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		if c != nil {
			_ = c.Close()
		}
		return false
	}
	a.conn = c
	return true
}

func (a *activeTransfer) abort() {
	a.mu.Lock()
	a.closed = true
	cancel := a.cancel
	c := a.conn
	a.conn = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if c != nil {
		_ = c.Close()
	}
}

type directWaiter struct {
	ch                   chan net.Conn
	expectedSourceHostID string
	closed               bool
}

type execLedgerRecord struct {
	RunID      string                 `json:"run_id"`
	AttemptID  int64                  `json:"attempt_id"`
	Result     protocol.ExecResultMsg `json:"result"`
	Stdout     string                 `json:"stdout,omitempty"`
	Stderr     string                 `json:"stderr,omitempty"`
	FinishedAt time.Time              `json:"finished_at"`
}

// Executor 在 Agent 本地负责高权限/降权（RunAsUser）命令执行、独立生命周期账本以及 2.60 GiB 级大文件断点续传。
type Executor struct {
	controlAddr string
	dataDir     string

	tlsMu  sync.RWMutex
	tlsCfg *tls.Config

	mu          sync.Mutex
	running     map[string]*runningExec // runID:attemptID -> active exec
	lastCleanup time.Time

	txMu             sync.Mutex
	activeTransfers  map[string]*activeTransfer
	txSem            chan struct{}
	syncEveryBytes   int64
	progressInterval time.Duration
	lastTxCleanup    time.Time

	directMu   sync.Mutex
	directWait map[string]*directWaiter
}

func New(controlAddr, dataDir string, tlsCfg *tls.Config) *Executor {
	if dataDir == "" {
		dataDir = filepath.Join(os.TempDir(), "hostmoon-agent-state")
	}
	maxConc := 4
	if mem := detectSystemMemBytes(); mem > 0 && mem <= lowMemThresholdBytes {
		maxConc = 1
	}
	return &Executor{
		controlAddr:      controlAddr,
		dataDir:          dataDir,
		tlsCfg:           tlsCfg,
		running:          make(map[string]*runningExec),
		activeTransfers:  make(map[string]*activeTransfer),
		txSem:            make(chan struct{}, maxConc),
		syncEveryBytes:   defaultSyncEveryBytes,
		progressInterval: defaultProgressInterval,
		directWait:       make(map[string]*directWaiter),
	}
}

// UpdateTLSConfig 在证书自动续签后平滑切换数据面与直连使用的客户端 mTLS 配置。
func (e *Executor) UpdateTLSConfig(tlsCfg *tls.Config) {
	if tlsCfg == nil {
		return
	}
	e.tlsMu.Lock()
	e.tlsCfg = tlsCfg
	e.tlsMu.Unlock()
}

func (e *Executor) getTLSConfig() *tls.Config {
	e.tlsMu.RLock()
	cfg := e.tlsCfg
	e.tlsMu.RUnlock()
	return cfg
}

// SetTransferTuning 调整并发上限、checkpoint fsync 间隔与进度上报间隔（供测试与低配调优使用）。
func (e *Executor) SetTransferTuning(maxConcurrent int, syncEveryBytes int64, progressInterval time.Duration) {
	e.txMu.Lock()
	defer e.txMu.Unlock()
	if maxConcurrent > 0 {
		e.txSem = make(chan struct{}, maxConcurrent)
	}
	if syncEveryBytes > 0 {
		e.syncEveryBytes = syncEveryBytes
	}
	if progressInterval > 0 {
		e.progressInterval = progressInterval
	}
}

// ActiveTransferCount 返回所有进行中（含等待直连发送端、传输中、尚未最终提交回执）的文件传输总数。
func (e *Executor) ActiveTransferCount() int {
	e.txMu.Lock()
	defer e.txMu.Unlock()
	return len(e.activeTransfers)
}

func (e *Executor) Cancel(runID string, attemptID int64) {
	key := execKey(runID, attemptID)
	e.mu.Lock()
	entry, ok := e.running[key]
	e.mu.Unlock()
	if ok && entry != nil && entry.cancel != nil {
		entry.cancel()
	}
}

func execKey(runID string, attemptID int64) string {
	return fmt.Sprintf("%s:%d", runID, attemptID)
}

// buildRunAsConfig 根据 req.RunAsUser 构造进程凭据、干净环境变量与安全默认工作目录（边界 1, P1-8）。
// 若指定了 RunAsUser 但系统查无此用户或无法解析附加组，直接返回错误，绝不回退 root！
func buildRunAsConfig(runAsUser string, reqEnv map[string]string) (*syscall.Credential, []string, string, error) {
	runAsUser = strings.TrimSpace(runAsUser)
	if runAsUser == "" {
		env := mergeEnv(os.Environ(), map[string]string{
			"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		})
		if len(reqEnv) > 0 {
			env = mergeEnv(env, reqEnv)
		}
		return nil, env, "", nil
	}

	u, err := user.Lookup(runAsUser)
	if err != nil {
		return nil, nil, "", fmt.Errorf("run_as_user %q lookup failed: %w", runAsUser, err)
	}
	uid64, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, nil, "", fmt.Errorf("invalid uid %q for user %q: %w", u.Uid, runAsUser, err)
	}
	gid64, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, nil, "", fmt.Errorf("invalid gid %q for user %q: %w", u.Gid, runAsUser, err)
	}

	gids, gerr := u.GroupIds()
	if gerr != nil {
		return nil, nil, "", fmt.Errorf("lookup supplementary groups for user %q failed: %w", runAsUser, gerr)
	}
	seen := make(map[uint32]struct{}, len(gids)+1)
	groups := make([]uint32, 0, len(gids)+1)
	for _, gs := range gids {
		gv, perr := strconv.ParseUint(gs, 10, 32)
		if perr != nil {
			continue
		}
		g32 := uint32(gv)
		if _, ok := seen[g32]; !ok {
			seen[g32] = struct{}{}
			groups = append(groups, g32)
		}
	}
	primaryGid := uint32(gid64)
	if _, ok := seen[primaryGid]; !ok {
		groups = append(groups, primaryGid)
	}
	cred := &syscall.Credential{
		Uid:    uint32(uid64),
		Gid:    primaryGid,
		Groups: groups,
	}

	// 降权执行时构造干净环境，绝不泄漏 root 进程的敏感环境变量
	baseEnv := []string{
		"HOME=" + u.HomeDir,
		"USER=" + u.Username,
		"LOGNAME=" + u.Username,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	}
	if len(reqEnv) > 0 {
		baseEnv = mergeEnv(baseEnv, reqEnv)
	}

	defaultWorkDir := "/tmp"
	if u.HomeDir != "" {
		if fi, serr := os.Stat(u.HomeDir); serr == nil && fi.IsDir() {
			defaultWorkDir = u.HomeDir
		}
	}
	return cred, baseEnv, defaultWorkDir, nil
}

func mergeEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	idxByKey := make(map[string]int, len(base))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if pos, exists := idxByKey[k]; exists {
			out[pos] = kv
		} else {
			idxByKey[k] = len(out)
			out = append(out, kv)
		}
	}
	for k, v := range overrides {
		if k == "" {
			continue
		}
		kv := k + "=" + v
		if pos, exists := idxByKey[k]; exists {
			out[pos] = kv
		} else {
			idxByKey[k] = len(out)
			out = append(out, kv)
		}
	}
	return out
}

// RunExec 执行 shell (`sh -s`) 或 python (`python3 -u -`)：
// - 执行上下文完全独立于控制面会话（O-03），控制面断连绝不杀正在运行的脚本；
// - 仅收到显式 Cancel 或到达 TimeoutSec 时以 TERM -> 5s -> KILL 终止整个进程组；
// - 设置 cmd.WaitDelay = 2s，避免 `cmd &` 拉起后台子进程导致卡死超时（A-04）；
// - 支持 RunAsUser 真实 UID/GID/辅助组切换，查无此用户直接报错绝不回退 root；
// - 输出在 UTF-8 边界安全切块且 stdout/stderr 共享 maxOut 上限（A-15），完毕后落盘本地账本供 MsgExecQuery 补收。
func (e *Executor) RunExec(req protocol.ExecReqMsg, sendOut func(stream, data string)) protocol.ExecResultMsg {
	timeout := time.Duration(req.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	maxOut := req.MaxOutBytes
	if maxOut <= 0 {
		maxOut = 512 * 1024
	}

	key := execKey(req.RunID, req.AttemptID)
	execCtx, cancel := context.WithCancel(context.Background())
	entry := &runningExec{cancel: cancel}

	e.mu.Lock()
	if _, exists := e.running[key]; exists {
		e.mu.Unlock()
		cancel()
		return protocol.ExecResultMsg{
			RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: "execution already running",
		}
	}
	e.running[key] = entry
	e.mu.Unlock()

	release := func() {
		cancel()
		e.mu.Lock()
		if cur, ok := e.running[key]; ok && cur == entry {
			delete(e.running, key)
		}
		e.mu.Unlock()
	}
	backgroundCleanup := false
	defer func() {
		if !backgroundCleanup {
			release()
		}
	}()

	finishAndPersist := func(res protocol.ExecResultMsg, stdoutStr, stderrStr string) protocol.ExecResultMsg {
		e.saveExecLedger(execLedgerRecord{
			RunID:      req.RunID,
			AttemptID:  req.AttemptID,
			Result:     res,
			Stdout:     stdoutStr,
			Stderr:     stderrStr,
			FinishedAt: time.Now().UTC(),
		})
		return res
	}

	cred, env, defaultWorkDir, err := buildRunAsConfig(req.RunAsUser, req.Env)
	if err != nil {
		return finishAndPersist(protocol.ExecResultMsg{
			RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: err.Error(),
		}, "", "")
	}

	var cmd *exec.Cmd
	if req.Kind == model.StepPython {
		cmd = exec.Command("python3", "-u", "-")
	} else {
		cmd = exec.Command("sh", "-s")
	}
	cmd.Stdin = strings.NewReader(req.Script)
	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	} else if defaultWorkDir != "" {
		cmd.Dir = defaultWorkDir
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:    true,
		Credential: cred,
	}
	// 修复 A-04：主进程退出后最多等待管道排空 2 秒即正常结束，不再因后台子进程继承 stdio 导致卡死超时被 SIGKILL
	cmd.WaitDelay = 2 * time.Second

	acc := newOutputAccumulator(maxOut, sendOut)
	stdoutW := acc.writer("stdout")
	stderrW := acc.writer("stderr")
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	if err := cmd.Start(); err != nil {
		return finishAndPersist(protocol.ExecResultMsg{
			RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: err.Error(),
		}, "", "")
	}

	pgid := cmd.Process.Pid
	var waitErr error
	waitDone := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(waitDone)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var timedOut, cancelled bool
	select {
	case <-waitDone:
		// 组长和取消同时就绪时，仍需对同组后台子进程执行清理。
		cancelled = execCtx.Err() != nil
	case <-timer.C:
		timedOut = true
	case <-execCtx.Done():
		cancelled = true
	}

	// 只有 cmd.Wait 返回、输出管道排空后才可读取 ProcessState 并封存账本。
	finish := func() protocol.ExecResultMsg {
		stdoutW.Flush()
		stderrW.Flush()
		stdoutStr, stderrStr, truncated := acc.snapshot()

		res := protocol.ExecResultMsg{
			RunID:     req.RunID,
			AttemptID: req.AttemptID,
			TimedOut:  timedOut,
			Cancelled: cancelled,
			Truncated: truncated,
		}

		switch {
		case timedOut:
			res.ExitCode = 124
			res.Error = "command timed out"
		case cancelled:
			res.ExitCode = 130
			res.Error = "command cancelled"
		case errors.Is(waitErr, exec.ErrWaitDelay):
			// A-04：后台子进程继承了 stdio，主进程已退出且超过 WaitDelay，按主进程真实退出状态结算
			applyProcessState(&res, cmd.ProcessState, nil)
		case waitErr != nil:
			if ee, ok := waitErr.(*exec.ExitError); ok {
				applyProcessState(&res, ee.ProcessState, ee)
			} else {
				res.ExitCode = -1
				res.Error = waitErr.Error()
			}
		default:
			res.ExitCode = 0
		}

		return finishAndPersist(res, stdoutStr, stderrStr)
	}

	if (timedOut || cancelled) && !stopExecGroup(pgid, waitDone) {
		// 内核仍未确认进程组退出。保留运行槽位，并停止向已结束的
		// RPC 投递输出。后续对账只能在整个进程组退出后取得终态。
		acc.mu.Lock()
		acc.sendOut = nil
		acc.mu.Unlock()
		backgroundCleanup = true
		go func() {
			defer release()
			<-waitDone
			for !execGroupGone(pgid) {
				time.Sleep(time.Second)
			}
			finish()
		}()
		return protocol.ExecResultMsg{
			RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1,
			CleanupPending: true, Error: "process group termination unconfirmed",
		}
	}
	return finish()
}

func execGroupGone(pgid int) bool {
	return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}

// 组长退出并不意味着所有子进程均已收尾。Wait 只执行一次，进程组
// 独立按 TERM 宽限期和 KILL 后核实期限检查，正常结束无需固定等待。
func stopExecGroup(pgid int, waitDone <-chan struct{}) bool {
	if pgid <= 0 {
		return false
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	grace := time.NewTimer(5 * time.Second)
	defer grace.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	killed := false
	for {
		if waitDone == nil && execGroupGone(pgid) {
			return true
		}
		select {
		case <-waitDone:
			waitDone = nil
		case <-tick.C:
		case <-grace.C:
			if killed {
				return waitDone == nil && execGroupGone(pgid)
			}
			if !execGroupGone(pgid) {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
			killed = true
			grace.Reset(2 * time.Second)
		}
	}
}

func applyProcessState(res *protocol.ExecResultMsg, ps *os.ProcessState, fallbackErr error) {
	if ps == nil {
		if fallbackErr != nil {
			res.ExitCode = -1
			res.Error = fallbackErr.Error()
		}
		return
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		sig := ws.Signal()
		res.ExitCode = 128 + int(sig)
		res.Error = fmt.Sprintf("killed by %s", sig.String())
		return
	}
	res.ExitCode = ps.ExitCode()
}

// QueryExec 响应控制面重连后的 MsgExecQuery 补收请求（O-03）。
func (e *Executor) QueryExec(runID string, attemptID int64) protocol.ExecQueryRespMsg {
	resp := protocol.ExecQueryRespMsg{
		RunID:     runID,
		AttemptID: attemptID,
		Status:    "not_found",
	}
	if runID == "" {
		return resp
	}
	key := execKey(runID, attemptID)
	e.mu.Lock()
	_, isRunning := e.running[key]
	e.mu.Unlock()
	if isRunning {
		resp.Status = "running"
		return resp
	}

	p := e.execLedgerPath(runID, attemptID)
	raw, err := os.ReadFile(p)
	if err != nil {
		return resp
	}
	var rec execLedgerRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return resp
	}
	resCopy := rec.Result
	resp.Status = "finished"
	resp.Result = &resCopy
	resp.Stdout = rec.Stdout
	resp.Stderr = rec.Stderr
	return resp
}

func (e *Executor) execLedgerPath(runID string, attemptID int64) string {
	return filepath.Join(e.dataDir, "runs", fmt.Sprintf("%s_%d.json", sanitizeFileToken(runID), attemptID))
}

func (e *Executor) saveExecLedger(rec execLedgerRecord) {
	if e.dataDir == "" || rec.RunID == "" {
		return
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return
	}
	_ = lifecycle.WriteFileAtomic(e.execLedgerPath(rec.RunID, rec.AttemptID), raw, 0o600)

	now := time.Now()
	e.mu.Lock()
	shouldClean := now.Sub(e.lastCleanup) > 10*time.Minute
	if shouldClean {
		e.lastCleanup = now
	}
	e.mu.Unlock()
	if shouldClean {
		cleanupDirOlderThan(filepath.Join(e.dataDir, "runs"), execLedgerRetention)
	}
}

func cleanupDirOlderThan(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, ent.Name()))
		}
	}
}

func sanitizeFileToken(s string) string {
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// --- UTF-8 安全流式输出累加器（A-15） ---

type outputAccumulator struct {
	mu           sync.Mutex
	maxOut       int
	totalWritten int
	truncated    bool
	stdoutBuf    bytes.Buffer
	stderrBuf    bytes.Buffer
	sendOut      func(stream, data string)
}

func newOutputAccumulator(maxOut int, sendOut func(stream, data string)) *outputAccumulator {
	return &outputAccumulator{
		maxOut:  maxOut,
		sendOut: sendOut,
	}
}

func (a *outputAccumulator) writer(stream string) *utf8StreamWriter {
	return &utf8StreamWriter{acc: a, stream: stream}
}

func (a *outputAccumulator) emit(stream string, data []byte) {
	if len(data) == 0 {
		return
	}
	a.mu.Lock()
	if a.totalWritten >= a.maxOut {
		a.truncated = true
		a.mu.Unlock()
		return
	}
	remain := a.maxOut - a.totalWritten
	chunk := data
	if len(chunk) > remain {
		chunk = truncateValidUTF8(chunk, remain)
		a.truncated = true
	}
	if len(chunk) == 0 {
		a.truncated = true
		a.mu.Unlock()
		return
	}
	a.totalWritten += len(chunk)
	if stream == "stderr" {
		_, _ = a.stderrBuf.Write(chunk)
	} else {
		_, _ = a.stdoutBuf.Write(chunk)
	}
	outStr := string(chunk)
	sendFn := a.sendOut
	a.mu.Unlock()

	if sendFn != nil {
		sendFn(stream, outStr)
	}
}

func (a *outputAccumulator) snapshot() (stdout, stderr string, truncated bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stdoutBuf.String(), a.stderrBuf.String(), a.truncated
}

type utf8StreamWriter struct {
	acc     *outputAccumulator
	stream  string
	mu      sync.Mutex
	pending []byte
}

func (w *utf8StreamWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	var buf []byte
	if len(w.pending) > 0 {
		buf = make([]byte, 0, len(w.pending)+len(p))
		buf = append(buf, w.pending...)
		buf = append(buf, p...)
		w.pending = nil
	} else {
		buf = p
	}
	ready, tail := splitIncompleteUTF8Tail(buf)
	if len(tail) > 0 {
		w.pending = append([]byte(nil), tail...)
	}
	w.mu.Unlock()

	if len(ready) > 0 {
		w.acc.emit(w.stream, ready)
	}
	return len(p), nil
}

func (w *utf8StreamWriter) Flush() {
	w.mu.Lock()
	rem := w.pending
	w.pending = nil
	w.mu.Unlock()
	if len(rem) > 0 {
		w.acc.emit(w.stream, rem)
	}
}

// splitIncompleteUTF8Tail 检查字节切片末尾 1-3 字节是否为被截断的不完整多字节 UTF-8 序列。
func splitIncompleteUTF8Tail(b []byte) (ready, tail []byte) {
	n := len(b)
	if n == 0 {
		return nil, nil
	}
	// 从末尾往前最多检查 3 字节寻找多字节 UTF-8 起始字节
	maxLookback := 3
	if n < maxLookback {
		maxLookback = n
	}
	for i := 1; i <= maxLookback; i++ {
		idx := n - i
		c := b[idx]
		if c < 0x80 {
			// ASCII 字节，说明后续不存在不完整多字节序列
			return b, nil
		}
		if utf8.RuneStart(c) {
			if !utf8.FullRune(b[idx:]) {
				return b[:idx], b[idx:]
			}
			return b, nil
		}
	}
	return b, nil
}

// truncateValidUTF8 在不超过 maxBytes 的前提下按 UTF-8 字符边界安全截断，防止产生半字符乱码。
func truncateValidUTF8(b []byte, maxBytes int) []byte {
	if maxBytes <= 0 {
		return nil
	}
	if len(b) <= maxBytes {
		return b
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	if cut == 0 {
		return nil
	}
	// 检查起点处的 rune 是否完整包含在 b[:maxBytes] 中
	if !utf8.FullRune(b[cut:maxBytes]) {
		return b[:cut]
	}
	return b[:maxBytes]
}

// HandleDirectDataConn 接收直连模式大文件流，核验对端 mTLS 证书身份与预期 SourceHostID 后交接给对应等待协程（P0-5, P1-2, A-18）。
func (e *Executor) HandleDirectDataConn(conn net.Conn, peer pki.PeerIdentity) {
	if peer.HostID == "" || peer.InstallationID == "" {
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	typ, payload, err := protocol.ReadFrame(conn)
	if err != nil || typ != protocol.MsgTransferInit {
		_ = conn.Close()
		return
	}
	var hdr struct {
		TransferID string `json:"transfer_id"`
	}
	if json.Unmarshal(payload, &hdr) != nil || hdr.TransferID == "" {
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})

	e.directMu.Lock()
	w, ok := e.directWait[hdr.TransferID]
	if ok && !w.closed {
		// P1-2：直连接收端强制核验对端 HostID 等于调度器下发的 SourceHostID；
		// 不匹配时直接丢弃恶意连接且绝不消费等待槽，防止同舰队节点劫持写盘或抢占 DoS！
		if w.expectedSourceHostID != "" && peer.HostID != w.expectedSourceHostID {
			e.directMu.Unlock()
			_ = conn.Close()
			return
		}
		delete(e.directWait, hdr.TransferID)
		select {
		case w.ch <- conn:
			e.directMu.Unlock()
			return
		default:
		}
	}
	e.directMu.Unlock()
	_ = conn.Close()
}

func detectSystemMemBytes() uint64 {
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return 0
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "MemTotal:") {
				f := strings.Fields(line)
				if len(f) >= 2 {
					v, err := strconv.ParseUint(f[1], 10, 64)
					if err == nil {
						return v * 1024
					}
				}
			}
		}
		return 0
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			if v, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64); err == nil {
				return v
			}
		}
	}
	return 0
}
