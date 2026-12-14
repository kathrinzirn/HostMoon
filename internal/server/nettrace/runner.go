package nettrace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"hostmoon/internal/server/alerting"
	"hostmoon/internal/server/scheduler"
	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	settingKeyNetTraceConfig = "net_trace_config"
	traceParallelism         = 2
	traceRPCTimeout          = 50 * time.Second
)

// RunStatus 描述某观测源当前的异步路由追踪进度。
type RunStatus struct {
	Running   bool      `json:"running"`
	SourceID  string    `json:"source_host_id,omitempty"`
	Total     int       `json:"total"`
	Done      int       `json:"done"`
	Failed    int       `json:"failed"`
	StartedAt time.Time `json:"started_at,omitempty"`
	Message   string    `json:"message,omitempty"`
}

// AgentTraceRunner 由控制面 agentgw.Gateway 实现，用于触发 Agent 内置纯 Go 路由追踪 RPC。
type AgentTraceRunner interface {
	IsOnline(hostID string) bool
	RunTraceRoute(ctx context.Context, hostID string, req protocol.TraceRouteReq) (protocol.TraceRouteResp, error)
}

// ErrAgentTraceUpgradeRequired 表示目标节点 Agent 尚未升级至内置路由追踪版本。
var ErrAgentTraceUpgradeRequired = errors.New("该节点 Agent 暂未内置路由追踪引擎，请先升级 Agent")

// errTraceTransportAborted 标记因节点重启/离线或控制面停机导致的传输层中断（不写库毒化历史路由，并熔断当前批次）。
var errTraceTransportAborted = errors.New("trace transport aborted")

// Manager 负责中国四网基于 Agent 内置引擎的自动/手动路由追踪、控制面批量 GeoIP/ASN 富化、线路标注、历史留存与路由变动告警。
type Manager struct {
	meta            *storage.MetaStore
	exec            AgentTraceRunner
	alerts          *alerting.Engine
	geoV4           *GeoV4Enricher
	enricher        *ASNEnricher
	nowFn           func() time.Time
	v4Endpoint      string
	httpClient      *http.Client
	reconnectWait   time.Duration
	reconnectPoll   time.Duration
	reconnectSettle time.Duration

	mu           sync.Mutex
	running      map[string]*RunStatus // sourceHostID -> progress ("__all__" 表示全局轮询)
	sweepRunning bool
}

func NewManager(meta *storage.MetaStore, exec AgentTraceRunner, alerts *alerting.Engine) *Manager {
	m := &Manager{
		meta:            meta,
		exec:            exec,
		alerts:          alerts,
		geoV4:           NewGeoV4Enricher(),
		enricher:        NewASNEnricher(),
		nowFn:           time.Now,
		v4Endpoint:      DefaultNextTraceAPIV4Endpoint,
		reconnectWait:   12 * time.Second,
		reconnectPoll:   400 * time.Millisecond,
		reconnectSettle: 600 * time.Millisecond,
		running:         make(map[string]*RunStatus),
	}
	m.runStartupBackfillRoutePaths()
	m.cleanupStaleFailedTraces()
	return m
}

// cleanupStaleFailedTraces 在控制面启动时幂等清理两类历史脏失败记录：
// 1. 因 Agent 升级重启或控制面热切换产生的传输层瞬断（agent offline / EOF）假失败记录；
// 2. 纯 IPv4（或纯 IPv6）节点因缺少协议栈残留的失败记录。
func (m *Manager) cleanupStaleFailedTraces() {
	if m.meta == nil {
		return
	}
	if n, err := m.meta.DeleteTransientFailedNetTraces(); err == nil && n > 0 {
		log.Printf("[nettrace] cleaned %d transient transport-failed trace records", n)
	}
	hosts, err := m.meta.ListHosts()
	if err != nil {
		return
	}
	for _, h := range hosts {
		if hostMissingFamily(h, "ipv6") {
			if n, err := m.meta.DeleteUnsupportedFamilyFailedNetTraces(h.ID, "ipv6"); err == nil && n > 0 {
				log.Printf("[nettrace] cleaned %d unsupported ipv6 failed trace records for host=%s (%s)", n, h.ID, h.Name)
			}
		}
		if hostMissingFamily(h, "ipv4") {
			if n, err := m.meta.DeleteUnsupportedFamilyFailedNetTraces(h.ID, "ipv4"); err == nil && n > 0 {
				log.Printf("[nettrace] cleaned %d unsupported ipv4 failed trace records for host=%s (%s)", n, h.ID, h.Name)
			}
		}
	}
}

const routePathBackfillSettingKey = "nettrace_route_path_backfill_v1"

func (m *Manager) runStartupBackfillRoutePaths() {
	if m.meta == nil {
		return
	}
	var done string
	if err := m.meta.GetSetting(routePathBackfillSettingKey, &done); err == nil && done == "done" {
		return
	}
	if m.backfillRoutePaths() {
		_ = m.meta.SetSetting(routePathBackfillSettingKey, "done")
	}
}

// BackfillRoutePaths 幂等回填历史成功追踪记录的完整路由路径 route_path（优先按 hops_json 精准重建，兜底按 route_signature 解析）。
func (m *Manager) BackfillRoutePaths() {
	m.backfillRoutePaths()
}

func (m *Manager) backfillRoutePaths() bool {
	if m.meta == nil {
		return false
	}
	for round := 0; round < 20; round++ {
		recs, err := m.meta.ListNetTracesMissingRoutePath(500)
		if err != nil {
			return false
		}
		if len(recs) == 0 {
			return true
		}
		updates := make(map[int64]string, len(recs))
		for _, rec := range recs {
			rp := ""
			if len(rec.Hops) > 0 {
				hopsCopy := make([]model.TraceHop, len(rec.Hops))
				copy(hopsCopy, rec.Hops)
				cls := ClassifyRoute(hopsCopy, rec.ISP)
				rp = strings.TrimSpace(cls.RoutePath)
			}
			if rp == "" {
				rp = BuildRoutePathFallback(rec.RouteSignature, rec.RouteLabel)
			}
			if rp == "" {
				rp = strings.TrimSpace(rec.RouteLabel)
			}
			if rp == "" {
				rp = "直连/未知"
			}
			updates[rec.ID] = rp
		}
		if err := m.meta.BatchUpdateNetTraceRoutePaths(updates); err != nil {
			log.Printf("[nettrace] backfill route_path failed: %v", err)
			return false
		}
		if len(recs) < 500 {
			return true
		}
	}
	return false
}

func (m *Manager) nowUTC() time.Time {
	if m.nowFn != nil {
		return m.nowFn().UTC()
	}
	return time.Now().UTC()
}

// DefaultConfig 返回默认路由追踪策略：开启、每天采集一次、TCP 模式、最多 24 跳、每跳 3 探针（对齐 NextTrace CLI 标准）、留存 90 天。
func DefaultConfig() model.TraceScheduleConfig {
	return model.TraceScheduleConfig{
		Enabled:       true,
		IntervalHours: 24,
		Timezone:      "Asia/Shanghai",
		Mode:          "tcp",
		MaxHops:       24,
		Queries:       3,
		KeepDays:      90,
	}
}

// GetConfig 读取平台路由追踪采集策略（对外永远脱敏，绝不返回 API v4 Token 明文），未配置时返回默认值。
func (m *Manager) GetConfig() model.TraceScheduleConfig {
	cfg := DefaultConfig()
	if m.meta == nil {
		return cfg
	}
	_ = m.meta.GetSetting(settingKeyNetTraceConfig, &cfg)
	normalizeConfig(&cfg)
	cfg.APIV4Token = ""
	cfg.ClearAPIV4Token = false
	cfg.APIV4TokenConfigured = false
	cfg.APIV4TokenHint = ""
	if tok := m.getAPIV4Token(); tok != "" {
		cfg.APIV4TokenConfigured = true
		cfg.APIV4TokenHint = maskTokenHint(tok)
	}
	return cfg
}

func normalizeConfig(cfg *model.TraceScheduleConfig) {
	if cfg.IntervalHours <= 0 {
		cfg.IntervalHours = 24
	}
	if cfg.IntervalHours > 24*30 {
		cfg.IntervalHours = 24 * 30
	}
	cfg.CronExpr = strings.TrimSpace(cfg.CronExpr)
	if strings.TrimSpace(cfg.Timezone) == "" {
		cfg.Timezone = "Asia/Shanghai"
	}
	// 统一使用 TCP 路由追踪，上限与 Agent 内置引擎保持一致（36 跳）
	cfg.Mode = "tcp"
	if cfg.MaxHops < 8 || cfg.MaxHops > 36 {
		cfg.MaxHops = 24
	}
	if cfg.Queries < 1 || cfg.Queries > 4 {
		cfg.Queries = 3
	}
	if cfg.KeepDays < 7 {
		cfg.KeepDays = 7
	}
	if cfg.KeepDays > 365 {
		cfg.KeepDays = 365
	}
}

// SaveConfig 校验并持久化平台路由追踪采集策略与加密的 NextTrace API v4 Token。
func (m *Manager) SaveConfig(in model.TraceScheduleConfig) (model.TraceScheduleConfig, error) {
	prev := m.GetConfig()
	rawToken := strings.TrimSpace(in.APIV4Token)
	clearToken := in.ClearAPIV4Token
	if !clearToken && rawToken != "" && rawToken != storage.SecretPlaceholder {
		if err := validateAPIV4Token(rawToken); err != nil {
			return prev, err
		}
	}

	normalizeConfig(&in)
	if in.CronExpr != "" {
		if _, err := scheduler.ComputeNextRun(in.CronExpr, in.Timezone, m.nowUTC()); err != nil {
			return prev, fmt.Errorf("无效的 Cron 表达式或时区: %w", err)
		}
	}
	in.LastRunAt = prev.LastRunAt
	now := m.nowUTC()
	in.UpdatedAt = now
	if in.Enabled {
		in.NextRunAt = m.computeNextRun(in, now)
	} else {
		in.NextRunAt = nil
	}

	if m.meta != nil {
		if clearToken {
			if err := m.meta.DeleteSetting(settingKeyNetTraceAPIV4Token); err != nil {
				return prev, fmt.Errorf("清除 NextTrace API v4 Token 失败: %w", err)
			}
		} else if rawToken != "" && rawToken != storage.SecretPlaceholder {
			if err := m.meta.SetSealedSetting(settingKeyNetTraceAPIV4Token, rawToken); err != nil {
				return prev, fmt.Errorf("保存 NextTrace API v4 Token 失败: %w", err)
			}
		}
	}
	if err := m.persistConfig(in); err != nil {
		return prev, err
	}
	return m.GetConfig(), nil
}

func (m *Manager) persistConfig(cfg model.TraceScheduleConfig) error {
	if m.meta == nil {
		return nil
	}
	// 严禁将任何明文 Token 或临时标记写入常规明文配置键
	cfg.APIV4Token = ""
	cfg.ClearAPIV4Token = false
	cfg.APIV4TokenConfigured = false
	cfg.APIV4TokenHint = ""
	return m.meta.SetSetting(settingKeyNetTraceConfig, cfg)
}

func (m *Manager) computeNextRun(cfg model.TraceScheduleConfig, from time.Time) *time.Time {
	if !cfg.Enabled {
		return nil
	}
	if cfg.CronExpr != "" {
		if nxt, err := scheduler.ComputeNextRun(cfg.CronExpr, cfg.Timezone, from); err == nil {
			return nxt
		}
	}
	nxt := from.Add(time.Duration(cfg.IntervalHours) * time.Hour).UTC()
	return &nxt
}

// GetRunStatus 返回指定源节点（或全局）当前的异步追踪进度。
func (m *Manager) GetRunStatus(sourceHostID string) RunStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.running[sourceHostID]; ok && st != nil {
		return *st
	}
	return RunStatus{Running: false, SourceID: sourceHostID}
}

// chinaTraceTarget 描述去重后的单条中国四网追踪任务。
type chinaTraceTarget struct {
	TargetID   string
	TargetName string
	Address    string
	TCPPort    int
	IATA       string
	ISP        string
	Family     string // ipv4 | ipv6
}

// resolveChinaTargetsForHost 按城市 IATA、运营商、协议族去重，仅使用该观测源配置的 TCP 目标。
func (m *Manager) resolveChinaTargetsForHost(sourceHostID string) ([]chinaTraceTarget, error) {
	all, err := m.meta.ListNetProbeTargets(sourceHostID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]chinaTraceTarget)
	for _, t := range all {
		if !t.Enabled || t.Category != "china_isp" || t.Protocol != model.ProbeTCP ||
			strings.TrimSpace(t.TargetAddr) == "" || t.TargetPort <= 0 || t.TargetPort > 65535 {
			continue
		}
		iata := strings.ToUpper(strings.TrimSpace(t.IATA))
		isp := strings.TrimSpace(t.ISP)
		fam := inferTargetFamily(t)
		if iata == "" || isp == "" || fam == "" {
			continue
		}
		key := fam + "|" + iata + "|" + isp
		seen[key] = chinaTraceTarget{
			TargetID:   t.ID,
			TargetName: stripProtocolSuffix(t.Name),
			Address:    strings.TrimSpace(t.TargetAddr),
			TCPPort:    t.TargetPort,
			IATA:       iata,
			ISP:        isp,
			Family:     fam,
		}
	}
	// 只追踪此节点已启用的目标。保存全局模板不会向节点下发，也不会触发隐式探测。
	if len(seen) == 0 {
		return nil, errors.New("该观测源尚无启用的中国四网 TCP 目标，请先配置并应用四网模板")
	}
	out := make([]chinaTraceTarget, 0, len(seen))
	for _, v := range seen {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Family != out[j].Family {
			return out[i].Family < out[j].Family
		}
		if out[i].IATA != out[j].IATA {
			return out[i].IATA < out[j].IATA
		}
		return out[i].ISP < out[j].ISP
	})
	return out, nil
}

func inferTargetFamily(t model.NetProbeTarget) string {
	l := strings.ToLower(strings.TrimSpace(t.AddressFamily))
	if l == "ipv4" || l == "ipv6" {
		return l
	}
	low := strings.ToLower(t.TargetAddr + " " + t.Name)
	if strings.Contains(low, "ipv6") {
		return "ipv6"
	}
	return "ipv4"
}

func stripProtocolSuffix(name string) string {
	s := strings.TrimSpace(name)
	for _, suf := range []string{" TCP", " ICMP", " [TCP]", " [ICMP]"} {
		s = strings.TrimSuffix(s, suf)
	}
	return strings.TrimSpace(s)
}

// TraceSingle 执行单条 (sourceHostID, iata, isp, family) 的 NextTrace 路由追踪并落库、检测变动、触发告警。
func (m *Manager) TraceSingle(ctx context.Context, sourceHostID, iata, isp, family string) (*model.NetTraceRecord, error) {
	if m.exec == nil {
		return nil, errors.New("尚未初始化 Agent 网关")
	}
	host, err := m.meta.GetHost(sourceHostID)
	if err != nil {
		return nil, fmt.Errorf("未找到观测源节点: %w", err)
	}
	if !m.exec.IsOnline(sourceHostID) {
		return nil, fmt.Errorf("观测源节点 %s 当前离线", host.Name)
	}

	iata = strings.ToUpper(strings.TrimSpace(iata))
	isp = strings.TrimSpace(isp)
	family = strings.ToLower(strings.TrimSpace(family))
	if family != "ipv6" {
		family = "ipv4"
	}

	targets, err := m.resolveChinaTargetsForHost(sourceHostID)
	if err != nil {
		return nil, err
	}
	var chosen *chinaTraceTarget
	for i := range targets {
		if targets[i].IATA == iata && targets[i].ISP == isp && targets[i].Family == family {
			chosen = &targets[i]
			break
		}
	}
	if chosen == nil {
		return nil, fmt.Errorf("未找到已启用的中国四网 TCP 目标 (%s / %s / %s)，请先配置并应用四网模板", iata, isp, family)
	}

	cfg := m.GetConfig()
	rec, prev, changed, err := m.runOneTargetWithDiff(ctx, *host, *chosen, cfg)
	if err == nil && rec != nil && rec.Success && m.alerts != nil {
		m.alerts.EvaluateRouteBatch(*host, []model.RouteBatchItem{{Prev: prev, Curr: *rec, RouteChanged: changed}})
	}
	return rec, err
}

// hostMissingFamily 判断主机是否明确上报了协议栈能力且缺少指定协议族（ipv4 / ipv6）。
// 若 Capabilities 尚未上报任何协议栈标志或地址（如单测或极旧数据），返回 false 以保持兼容。
func hostMissingFamily(h model.Host, family string) bool {
	c := h.Capabilities
	hasStackInfo := c.HasIPv4 || c.HasIPv6 || len(c.IPv4Addrs) > 0 || len(c.IPv6Addrs) > 0
	if !hasStackInfo {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "ipv6":
		return !c.HasIPv6 && len(c.IPv6Addrs) == 0
	case "ipv4":
		return !c.HasIPv4 && len(c.IPv4Addrs) == 0
	default:
		return false
	}
}

// filterTargetsForHost 按观测源真实具备的 IPv4/IPv6 协议栈过滤无效追踪目标（如纯 IPv4 节点跳过 IPv6 四网追踪）。
func filterTargetsForHost(host model.Host, targets []chinaTraceTarget) []chinaTraceTarget {
	if len(targets) == 0 {
		return targets
	}
	out := make([]chinaTraceTarget, 0, len(targets))
	for _, t := range targets {
		if hostMissingFamily(host, t.Family) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// isTransientTransportText 识别因 Agent 重启/升级闪断或控制面热切换导致的传输层瞬断错误文本。
func isTransientTransportText(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	if low == "eof" || strings.HasSuffix(low, ": eof") || strings.Contains(low, "unexpected eof") {
		return true
	}
	for _, kw := range []string{
		"agent offline",
		"context canceled",
		"broken pipe",
		"connection reset",
		"session shutdown",
		"stream closed",
		"use of closed network connection",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// isTransientTransportErr 判断 RPC 错误是否属于传输层瞬断/节点掉线/停机取消，
// 此类错误不应写入 net_traces 毒化历史有效路由，而应尝试等待重连或中止当前批次。
func isTransientTransportErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	return isTransientTransportText(err.Error())
}

// waitHostOnline 在 Agent 升级或短暂重连窗口内轮询等待节点重新上线并短暂稳定，便于无缝重试恢复。
func (m *Manager) waitHostOnline(ctx context.Context, hostID string) bool {
	if m.exec == nil {
		return false
	}
	maxWait := m.reconnectWait
	if maxWait <= 0 {
		maxWait = 12 * time.Second
	}
	poll := m.reconnectPoll
	if poll <= 0 {
		poll = 400 * time.Millisecond
	}
	settle := m.reconnectSettle
	if settle < 0 {
		settle = 0
	}

	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	for {
		if m.exec.IsOnline(hostID) {
			if settle > 0 {
				st := time.NewTimer(settle)
				select {
				case <-ctx.Done():
					st.Stop()
					return false
				case <-st.C:
				}
			}
			return m.exec.IsOnline(hostID)
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
		}
	}
}

// TraceHostChinaISP 对指定观测源执行全部去重后的中国四网路由追踪（双并发，避免单节点负载过高）。
func (m *Manager) TraceHostChinaISP(ctx context.Context, sourceHostID string) ([]model.NetTraceRecord, error) {
	if m.exec == nil {
		return nil, errors.New("尚未初始化 Agent 网关")
	}
	host, err := m.meta.GetHost(sourceHostID)
	if err != nil {
		return nil, err
	}
	if !m.exec.IsOnline(sourceHostID) {
		return nil, fmt.Errorf("观测源节点 %s 当前离线", host.Name)
	}
	targets, err := m.resolveChinaTargetsForHost(sourceHostID)
	if err != nil {
		return nil, err
	}
	targets = filterTargetsForHost(*host, targets)
	if len(targets) == 0 {
		return nil, errors.New("该观测源暂无当前协议栈可用的中国四网探测目标")
	}

	m.mu.Lock()
	if cur, ok := m.running[sourceHostID]; ok && cur.Running {
		m.mu.Unlock()
		return nil, errors.New("该节点正在执行路由追踪中，请稍候")
	}
	st := &RunStatus{
		Running:   true,
		SourceID:  sourceHostID,
		Total:     len(targets),
		StartedAt: m.nowUTC(),
		Message:   fmt.Sprintf("正在对 %s 执行 %d 条四网路由追踪...", host.Name, len(targets)),
	}
	m.running[sourceHostID] = st
	m.mu.Unlock()

	return m.traceHostWithReservedSlot(ctx, *host, targets, st)
}

// StartHostTraceAsync 异步触发指定节点全量中国四网路由追踪，在持锁状态原子占位后立即返回进度（消除 sleep 竞态，P2-03）。
func (m *Manager) StartHostTraceAsync(sourceHostID string) (RunStatus, error) {
	if m.exec == nil {
		return RunStatus{}, errors.New("尚未初始化 Agent 网关")
	}
	host, err := m.meta.GetHost(sourceHostID)
	if err != nil {
		return RunStatus{}, err
	}
	if !m.exec.IsOnline(sourceHostID) {
		return RunStatus{}, fmt.Errorf("观测源节点 %s 当前离线", host.Name)
	}
	targets, err := m.resolveChinaTargetsForHost(sourceHostID)
	if err != nil {
		return RunStatus{}, err
	}
	targets = filterTargetsForHost(*host, targets)
	if len(targets) == 0 {
		return RunStatus{}, errors.New("该观测源暂无当前协议栈可用的中国四网探测目标")
	}

	m.mu.Lock()
	if cur, ok := m.running[sourceHostID]; ok && cur.Running {
		snap := *cur
		m.mu.Unlock()
		return snap, nil
	}
	st := &RunStatus{
		Running:   true,
		SourceID:  sourceHostID,
		Total:     len(targets),
		StartedAt: m.nowUTC(),
		Message:   fmt.Sprintf("正在对 %s 执行 %d 条四网路由追踪...", host.Name, len(targets)),
	}
	m.running[sourceHostID] = st
	snap := *st
	m.mu.Unlock()

	go func() {
		if _, err := m.traceHostWithReservedSlot(context.Background(), *host, targets, st); err != nil {
			log.Printf("[nettrace] async trace host=%s failed: %v", sourceHostID, err)
		}
	}()
	return snap, nil
}

// 多城市模板按实际可追踪目标及并发数分配时间，单节点最长占用一小时。
func traceBatchTimeout(targets int) time.Duration {
	rounds := (targets + traceParallelism - 1) / traceParallelism
	return min(time.Hour, max(12*time.Minute, time.Duration(rounds)*traceRPCTimeout))
}

func (m *Manager) traceHostWithReservedSlot(ctx context.Context, host model.Host, targets []chinaTraceTarget, st *RunStatus) ([]model.NetTraceRecord, error) {
	batchCtx, cancelBatch := context.WithTimeout(ctx, traceBatchTimeout(len(targets)))
	defer cancelBatch()
	needAgentUpgrade := false
	abortedByTransport := false
	defer func() {
		m.mu.Lock()
		if cur, ok := m.running[host.ID]; ok && cur == st {
			cur.Running = false
			switch {
			case needAgentUpgrade:
				cur.Message = "该节点 Agent 暂未内置路由追踪引擎，请先升级 Agent"
			case errors.Is(batchCtx.Err(), context.DeadlineExceeded):
				cur.Message = fmt.Sprintf("追踪超时，已结束 %d/%d 条任务", cur.Done, cur.Total)
			case ctx.Err() != nil:
				cur.Message = fmt.Sprintf("追踪已取消，已结束 %d/%d 条任务", cur.Done, cur.Total)
			case abortedByTransport:
				okCnt := cur.Done - cur.Failed
				if okCnt < 0 {
					okCnt = 0
				}
				cur.Message = fmt.Sprintf("节点连接中断，已中止批次（已完成 %d/%d，历史路由已保留）", okCnt, cur.Total)
			default:
				cur.Message = fmt.Sprintf("完成 %d/%d（失败 %d）", cur.Done, cur.Total, cur.Failed)
			}
		}
		m.mu.Unlock()
	}()

	cfg := m.GetConfig()
	results := make([]model.NetTraceRecord, len(targets))
	batchItems := make([]model.RouteBatchItem, 0, len(targets))
	sem := make(chan struct{}, traceParallelism)
	var wg sync.WaitGroup
	var resMu sync.Mutex

dispatch:
	for i, tgt := range targets {
		select {
		case <-batchCtx.Done():
			break dispatch
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(idx int, t chinaTraceTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			if batchCtx.Err() != nil {
				return
			}
			rec, prev, changed, runErr := m.runOneTargetWithDiff(batchCtx, host, t, cfg)
			m.mu.Lock()
			st.Done++
			if runErr != nil || (rec != nil && !rec.Success) {
				st.Failed++
			}
			if errors.Is(runErr, ErrAgentTraceUpgradeRequired) {
				needAgentUpgrade = true
				cancelBatch()
			} else if errors.Is(runErr, errTraceTransportAborted) {
				abortedByTransport = true
				cancelBatch()
			}
			m.mu.Unlock()
			if rec != nil {
				resMu.Lock()
				results[idx] = *rec
				if rec.Success {
					batchItems = append(batchItems, model.RouteBatchItem{
						Prev:         prev,
						Curr:         *rec,
						RouteChanged: changed,
					})
				}
				resMu.Unlock()
			}
		}(i, tgt)
	}
	wg.Wait()

	if len(batchItems) > 0 && m.alerts != nil {
		m.alerts.EvaluateRouteBatch(host, batchItems)
	}

	out := make([]model.NetTraceRecord, 0, len(results))
	for _, r := range results {
		if r.SourceHostID != "" {
			out = append(out, r)
		}
	}
	if errors.Is(batchCtx.Err(), context.DeadlineExceeded) {
		return out, batchCtx.Err()
	}
	return out, ctx.Err()
}

func (m *Manager) runOneTargetWithDiff(ctx context.Context, host model.Host, tgt chinaTraceTarget, cfg model.TraceScheduleConfig) (*model.NetTraceRecord, *model.NetTraceRecord, bool, error) {
	proto := "tcp"
	port := tgt.TCPPort
	if port <= 0 || port > 65535 || strings.TrimSpace(tgt.Address) == "" {
		return nil, nil, false, errors.New("请为四网追踪配置有效的目标地址和 TCP 端口")
	}

	rec := &model.NetTraceRecord{
		SourceHostID:   host.ID,
		SourceHostName: host.Name,
		TargetID:       tgt.TargetID,
		TargetName:     tgt.TargetName,
		TargetAddr:     tgt.Address,
		IATA:           tgt.IATA,
		ISP:            tgt.ISP,
		Family:         tgt.Family,
		Protocol:       proto,
		ASNPath:        []string{},
		CollectedAt:    m.nowUTC(),
	}

	// 若节点明确无对应协议栈（例如纯 IPv4 NAT 节点收到 IPv6 单线请求），直接提示而不写脏失败记录
	if hostMissingFamily(host, tgt.Family) {
		rec.Success = false
		rec.Error = fmt.Sprintf("此节点当前无公网 %s 网络，无法执行 %s 路由追踪", strings.ToUpper(tgt.Family), strings.ToUpper(tgt.Family))
		return rec, nil, false, errors.New(rec.Error)
	}

	// 检查 Agent 内置路由追踪能力（旧版本 Agent 明确提示升级，不再下发 shell 或向远端注入 API Token）
	capBackend := strings.TrimSpace(host.Capabilities.TraceV4Backend)
	if tgt.Family == "ipv6" {
		capBackend = strings.TrimSpace(host.Capabilities.TraceV6Backend)
	}
	if strings.TrimSpace(host.Capabilities.TraceV4Backend) == "" && strings.TrimSpace(host.Capabilities.TraceV6Backend) == "" {
		rec.Success = false
		rec.Error = ErrAgentTraceUpgradeRequired.Error()
		_ = m.meta.InsertNetTrace(rec)
		return rec, nil, false, ErrAgentTraceUpgradeRequired
	}
	if capBackend == "" || capBackend == "unsupported" {
		rec.Success = false
		rec.Error = fmt.Sprintf("此节点当前不支持 %s TCP 路由追踪", strings.ToUpper(tgt.Family))
		_ = m.meta.InsertNetTrace(rec)
		return rec, nil, false, errors.New(rec.Error)
	}

	if m.exec == nil {
		rec.Success = false
		rec.Error = "控制面路由追踪网关未就绪"
		_ = m.meta.InsertNetTrace(rec)
		return rec, nil, false, errors.New(rec.Error)
	}

	var traceResp protocol.TraceRouteResp
	var rpcErr error
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return nil, nil, false, fmt.Errorf("%w: %v", errTraceTransportAborted, ctx.Err())
		}
		attemptCtx, cancelAttempt := context.WithTimeout(ctx, traceRPCTimeout)
		traceResp, rpcErr = m.exec.RunTraceRoute(attemptCtx, host.ID, protocol.TraceRouteReq{
			RequestID: fmt.Sprintf("nt_%s_%s_%d", tgt.IATA, tgt.Family, time.Now().UnixNano()),
			Target:    tgt.Address,
			Port:      port,
			Family:    tgt.Family,
			MaxHops:   cfg.MaxHops,
			Queries:   cfg.Queries,
			// 严格低于 Linux 内核 1000ms 初始 SYN 重传 RTO，杜绝重传 SYN 触发的 ICMP 回包将 1000ms 等待混入跳点 RTT
			TimeoutMs: 900,
		})
		cancelAttempt()

		// 批次已超时或取消时，底层流可能返回普通读写错误，不应写入假失败记录。
		if ctx.Err() != nil {
			return nil, nil, false, fmt.Errorf("%w: %v", errTraceTransportAborted, ctx.Err())
		}
		transient := isTransientTransportErr(rpcErr) || (rpcErr == nil && isTransientTransportText(traceResp.Error))
		if !transient {
			break
		}
		// 首次遇到 Agent 重启/重连瞬断（EOF / agent offline）：等待短时重连后无缝重试 1 次
		if attempt == 0 && m.waitHostOnline(ctx, host.ID) {
			continue
		}
		cause := rpcErr
		if cause == nil {
			cause = errors.New(traceResp.Error)
		}
		return nil, nil, false, fmt.Errorf("%w: %v", errTraceTransportAborted, cause)
	}

	if rpcErr != nil {
		rec.Success = false
		rec.Error = fmt.Sprintf("路由追踪执行失败: %v", rpcErr)
		_ = m.meta.InsertNetTrace(rec)
		return rec, nil, false, errors.New(rec.Error)
	}
	if traceResp.Error != "" {
		rec.Success = false
		rec.Error = traceResp.Error
		_ = m.meta.InsertNetTrace(rec)
		return rec, nil, false, errors.New(rec.Error)
	}

	hops := convertRawTraceHops(traceResp.Hops, cfg.Queries)
	if len(hops) == 0 {
		rec.Success = false
		rec.Error = "未采集到有效路由跳点"
		_ = m.meta.InsertNetTrace(rec)
		return rec, nil, false, errors.New(rec.Error)
	}

	enrichCtx, cancelEnrich := context.WithTimeout(ctx, 30*time.Second)
	defer cancelEnrich()
	// 控制面统一批量 NextTrace API v4 GeoIP + PTR 富化（失败或无 Token 时保留全部原始跳点）
	if m.geoV4 != nil {
		m.geoV4.EnrichHops(enrichCtx, m.getAPIV4Token(), hops)
	}
	// 补全缺失的公网 BGP / IRR ASN，确保逐跳展示完整且线路归类精准
	if m.enricher != nil {
		m.enricher.EnrichHops(enrichCtx, hops)
	}

	cls := ClassifyRoute(hops, tgt.ISP)
	rec.ResolvedIP = traceResp.ResolvedIP
	if traceResp.Protocol != "" {
		rec.Protocol = traceResp.Protocol
	}
	rec.RouteLabel = cls.RouteLabel
	rec.RoutePath = cls.RoutePath
	rec.RouteDetail = cls.RouteDetail
	rec.RouteTier = cls.RouteTier
	rec.ASNPath = cls.ASNPath
	rec.RouteSignature = cls.RouteSignature
	rec.HopCount = countUniqueTraceTTLs(hops)
	rec.FinalRTTMs = roundTraceRTT(traceResp.FinalRTTMs)
	rec.Hops = hops
	rec.Success = true

	// 对比最近成功历史记录：先执行通用 5 条缺跳/多路径同集合顺位保态（零伪造原始 Hops 与 ASNPath），
	// 再在目标端点、实际解析 IP、协议与证据质量均可比时判定路由变动告警（防部分跳偶发 `*` 无回复造成假翻跳）。
	var (
		prev          *model.NetTraceRecord
		recentSuccess []model.NetTraceRecord
	)
	if hist, herr := m.meta.ListNetTraceHistory(host.ID, tgt.IATA, tgt.ISP, tgt.Family, stabilizeHistoryFetchLimit); herr == nil && len(hist) > 0 {
		recentSuccess = make([]model.NetTraceRecord, 0, len(hist))
		for _, hr := range hist {
			if hr.Success {
				recentSuccess = append(recentSuccess, hr)
			}
		}
		if len(recentSuccess) > 0 {
			cp := recentSuccess[0]
			prev = &cp
		}
	} else if latest, lerr := m.meta.GetLatestSuccessNetTraceForKey(host.ID, tgt.IATA, tgt.ISP, tgt.Family); lerr == nil && latest != nil {
		prev = latest
		recentSuccess = []model.NetTraceRecord{*latest}
	}

	stab := StabilizeRouteClassification(rec, recentSuccess)
	routeChanged := false
	hasEvidence := len(rec.ASNPath) > 0 && (traceResp.Reached || countPublicTraceTTLs(hops) >= 3)
	sameResolved := prev == nil || prev.ResolvedIP == "" || rec.ResolvedIP == "" || prev.ResolvedIP == rec.ResolvedIP
	if !stab.Held && hasEvidence && sameResolved && prev != nil && prev.RouteSignature != "" && rec.RouteSignature != "" &&
		prev.TargetAddr == rec.TargetAddr && prev.Protocol == rec.Protocol &&
		prev.RouteLabel != "直连/未知" && rec.RouteLabel != "直连/未知" {
		prevLabel := strings.TrimSpace(prev.RouteLabel)
		currLabel := strings.TrimSpace(rec.RouteLabel)
		if prevLabel != "" && currLabel != "" && !strings.EqualFold(prevLabel, currLabel) {
			rec.ChangedFrom = prevLabel
			routeChanged = true
		} else if normalizeRouteSignature(prevLabel, prev.RouteSignature) != normalizeRouteSignature(currLabel, rec.RouteSignature) &&
			!isMinorSignatureGap(*prev, *rec) {
			// 线路主标注未变动（如均为 4837/CUP-9929）时不写入 rec.ChangedFrom；
			// 若仅因落地前偶发 `*` 超时导致签名互为子集（如 10099>9929 <-> 10099>9929>4837）亦不视为路由变更。
			routeChanged = true
		}
	}

	if err := m.meta.InsertNetTrace(rec); err != nil {
		return rec, prev, routeChanged, err
	}

	return rec, prev, routeChanged, nil
}

// normalizeRouteSignature 将仅含自身主标签的冗余签名（如 "4837|4837" 与 "4837"）归一为同一等价形式，避免省网/匿名跳点抖动造成假签名差异。
func normalizeRouteSignature(label, sig string) string {
	lbl := strings.TrimSpace(label)
	s := strings.TrimSpace(sig)
	if s == "" {
		return lbl
	}
	if lbl != "" && strings.EqualFold(s, lbl+"|"+lbl) {
		return lbl
	}
	return s
}

// convertRawTraceHops 将 Agent 内置引擎返回的结构化跳点转为 TraceHop 切片：
// 同一 TTL 下若存在多路径多个不同响应 IP，各自独立成跳以防拼凑成一台路由器。
func convertRawTraceHops(raw []protocol.TraceRawHop, queries int) []model.TraceHop {
	if queries <= 0 {
		queries = 3
	}
	out := make([]model.TraceHop, 0, len(raw))
	for _, rh := range raw {
		if rh.Timeout || len(rh.Probes) == 0 {
			out = append(out, model.TraceHop{
				TTL:     rh.TTL,
				Timeout: true,
				LossPct: 100,
			})
			continue
		}
		// 按响应 IP 保持首次出现顺序分组
		order := make([]string, 0, len(rh.Probes))
		byIP := make(map[string][]float64, len(rh.Probes))
		for _, p := range rh.Probes {
			ipStr := strings.TrimSpace(p.IP)
			if ipStr == "" {
				continue
			}
			if _, ok := byIP[ipStr]; !ok {
				order = append(order, ipStr)
			}
			byIP[ipStr] = append(byIP[ipStr], p.RTTMs)
		}
		if len(order) == 0 {
			out = append(out, model.TraceHop{
				TTL:     rh.TTL,
				Timeout: true,
				LossPct: 100,
			})
			continue
		}
		totalRecv := len(rh.Probes)
		lossPct := 0.0
		if totalRecv < queries {
			lossPct = roundTraceRTT(float64(queries-totalRecv) * 100.0 / float64(queries))
		}
		for _, ipStr := range order {
			rtts := byIP[ipStr]
			minR, maxR, sumR := rtts[0], rtts[0], 0.0
			for _, r := range rtts {
				if r < minR {
					minR = r
				}
				if r > maxR {
					maxR = r
				}
				sumR += r
			}
			avgR := sumR / float64(len(rtts))
			out = append(out, model.TraceHop{
				TTL:      rh.TTL,
				IP:       ipStr,
				RTTMs:    roundTraceRTT(avgR),
				MinRTTMs: roundTraceRTT(minR),
				MaxRTTMs: roundTraceRTT(maxR),
				LossPct:  lossPct,
				Timeout:  false,
			})
		}
	}
	return out
}

func countUniqueTraceTTLs(hops []model.TraceHop) int {
	seen := make(map[int]struct{}, len(hops))
	for _, h := range hops {
		if h.TTL > 0 {
			seen[h.TTL] = struct{}{}
		}
	}
	return len(seen)
}

func countPublicTraceTTLs(hops []model.TraceHop) int {
	seen := make(map[int]struct{}, len(hops))
	for _, h := range hops {
		if !h.Timeout && h.IP != "" && h.ASN != "" && h.TTL > 0 {
			seen[h.TTL] = struct{}{}
		}
	}
	return len(seen)
}

func roundTraceRTT(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return float64(int64(v*100+0.5)) / 100.0
}

// StartScheduleLoop 启动平台级中国四网定时路由追踪循环（默认每天采集一次，尊重平台设置，支持动态修改频率与关闭）。
func (m *Manager) StartScheduleLoop(ctx context.Context) {
	// 启动时补齐 NextRunAt
	cfg := m.GetConfig()
	if cfg.Enabled && cfg.NextRunAt == nil {
		if cfg.LastRunAt == nil {
			// 首次启用但尚未跑过：3 分钟后执行首轮，避免刚启动 Agent 尚未全连上
			first := m.nowUTC().Add(3 * time.Minute)
			cfg.NextRunAt = &first
		} else {
			cfg.NextRunAt = m.computeNextRun(cfg, *cfg.LastRunAt)
		}
		_ = m.persistConfig(cfg)
	}

	tk := time.NewTicker(2 * time.Minute)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			m.tickSchedule(ctx)
		}
	}
}

func (m *Manager) tickSchedule(ctx context.Context) {
	cfg := m.GetConfig()
	if !cfg.Enabled {
		return
	}
	now := m.nowUTC()
	if cfg.NextRunAt != nil && now.Before(*cfg.NextRunAt) {
		return
	}

	m.mu.Lock()
	if m.sweepRunning {
		m.mu.Unlock()
		return
	}
	m.sweepRunning = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.sweepRunning = false
		m.mu.Unlock()
	}()

	completed := m.runScheduledSweep(ctx, cfg, true)
	// 仅在全集群巡扫完整结束（未被控制面停机/热更新打断）后推进 NextRunAt，
	// 若中途重启控制面，下次启动后将自动断点续跑并跳过近期已完整成功的节点。
	if !completed || ctx.Err() != nil {
		return
	}

	doneAt := m.nowUTC()
	latestCfg := m.GetConfig()
	latestCfg.LastRunAt = &doneAt
	latestCfg.NextRunAt = m.computeNextRun(latestCfg, doneAt)
	latestCfg.UpdatedAt = doneAt
	_ = m.persistConfig(latestCfg)

	if purged, err := m.meta.PurgeOldNetTraces(latestCfg.KeepDays); err == nil && purged > 0 {
		log.Printf("[nettrace] purged %d expired trace records (>%d days)", purged, latestCfg.KeepDays)
	}
}

func sweepFreshWindow(cfg model.TraceScheduleConfig) time.Duration {
	if strings.TrimSpace(cfg.CronExpr) != "" {
		return 20 * time.Minute
	}
	h := cfg.IntervalHours
	if h <= 0 {
		h = 24
	}
	w := time.Duration(h) * time.Hour / 4
	if w < 30*time.Minute {
		return 30 * time.Minute
	}
	if w > 4*time.Hour {
		return 4 * time.Hour
	}
	return w
}

func (m *Manager) hostHasAllFreshTraces(host model.Host, targets []chinaTraceTarget, freshWindow time.Duration) bool {
	if m.meta == nil || len(targets) == 0 || freshWindow <= 0 {
		return false
	}
	latest, err := m.meta.ListLatestNetTraceSummaries(host.ID)
	if err != nil || len(latest) < len(targets) {
		return false
	}
	cutoff := m.nowUTC().Add(-freshWindow)
	freshSet := make(map[string]bool, len(latest))
	for _, r := range latest {
		if r.Success && !r.CollectedAt.Before(cutoff) {
			key := strings.ToLower(r.Family) + "|" + strings.ToUpper(r.IATA) + "|" + strings.TrimSpace(r.ISP)
			freshSet[key] = true
		}
	}
	for _, t := range targets {
		key := strings.ToLower(t.Family) + "|" + strings.ToUpper(t.IATA) + "|" + strings.TrimSpace(t.ISP)
		if !freshSet[key] {
			return false
		}
	}
	return true
}

func (m *Manager) runScheduledSweep(ctx context.Context, cfg model.TraceScheduleConfig, skipFresh bool) bool {
	if m.meta == nil || m.exec == nil {
		return false
	}
	targets, err := m.meta.ListNetProbeTargets("")
	if err != nil {
		return false
	}
	hostSet := make(map[string]struct{})
	for _, t := range targets {
		if t.Enabled && t.Category == "china_isp" && t.Protocol == model.ProbeTCP && t.SourceHostID != "" {
			hostSet[t.SourceHostID] = struct{}{}
		}
	}
	hostIDs := make([]string, 0, len(hostSet))
	for id := range hostSet {
		hostIDs = append(hostIDs, id)
	}
	slices.Sort(hostIDs)

	freshWindow := sweepFreshWindow(cfg)

	for _, hid := range hostIDs {
		if ctx.Err() != nil {
			return false
		}
		if !m.exec.IsOnline(hid) {
			continue
		}
		h, err := m.meta.GetHost(hid)
		if err != nil || h.Status == model.HostStatusMaintenance || h.Status == model.HostStatusRetired {
			continue
		}
		if skipFresh {
			hostTargets, tErr := m.resolveChinaTargetsForHost(hid)
			if tErr == nil {
				hostTargets = filterTargetsForHost(*h, hostTargets)
				if len(hostTargets) == 0 || m.hostHasAllFreshTraces(*h, hostTargets, freshWindow) {
					continue
				}
			}
		}
		recs, err := m.TraceHostChinaISP(ctx, hid)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			log.Printf("[nettrace] scheduled trace host=%s (%s) err: %v", hid, h.Name, err)
		} else {
			okCnt := 0
			for _, r := range recs {
				if r.Success {
					okCnt++
				}
			}
			log.Printf("[nettrace] scheduled trace host=%s (%s) done: %d/%d ok", hid, h.Name, okCnt, len(recs))
		}
	}
	return ctx.Err() == nil
}
