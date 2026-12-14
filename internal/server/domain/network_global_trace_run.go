package domain

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

type GlobalTraceQuery struct {
	SourceHostID string `json:"source_host_id"`
	TargetHostID string `json:"target_host_id"`
	Family       string `json:"family"`
	Limit        int    `json:"limit,omitempty"`
	Cursor       string `json:"cursor,omitempty"`
}

type GlobalTraceHistory struct {
	Protocol        string                   `json:"protocol"`              // 下一轮配置。历史条目保留采集时的实际协议和目标端口。
	SourcePort      int                      `json:"source_port,omitempty"` // 指向观测源的目标端口（回程）
	TargetPort      int                      `json:"target_port,omitempty"` // 指向对端的目标端口（去程）
	Source          GlobalTraceNode          `json:"source"`
	Target          GlobalTraceNode          `json:"target"`
	Selected        bool                     `json:"selected"`
	Scheduled       bool                     `json:"scheduled"`
	IntervalHours   int                      `json:"interval_hours"`
	CanConfigure    bool                     `json:"can_configure"`
	CanRun          bool                     `json:"can_run"`
	CanEditGeo      bool                     `json:"can_edit_geo"`
	Reason          string                   `json:"reason,omitempty"`
	Warning         string                   `json:"warning,omitempty"`
	Running         bool                     `json:"running"`
	LastError       string                   `json:"last_error,omitempty"`
	Items           []model.GlobalTraceRound `json:"items"`
	NextCursor      string                   `json:"next_cursor,omitempty"`
	HistoryRevision string                   `json:"history_revision,omitempty"`
}

type globalTraceJob struct {
	cancel    context.CancelFunc
	scheduled bool
}

type globalTraceState struct {
	mu       sync.Mutex
	running  map[model.GlobalTraceLink]globalTraceJob
	failures map[model.GlobalTraceLink]string
}

func (s *Service) authorizeGlobalTrace(caller Caller, scope model.TokenScope, req GlobalTraceQuery) (model.GlobalTraceLink, error) {
	l := model.NewGlobalTraceLink(req.SourceHostID, req.TargetHostID, req.Family)
	if err := s.Authorize(caller, scope, l.A, l.B); err != nil {
		return l, err
	}
	if !l.Valid() {
		return l, fmt.Errorf("%w: 请选择不同的两台主机并指定 ipv4 或 ipv6", ErrBadRequest)
	}
	return l, nil
}

// 同一对端可能同时有多种协议。保留实际发起方，防止在逆向视图中跨网络使用自动登记的私网地址。
type traceOrigins struct{ fromA, fromB bool }

func (s *Service) activeGlobalLinks() (map[model.GlobalTraceLink]traceOrigins, error) {
	targets, err := s.Meta.ListNetProbeTargets("")
	if err != nil {
		return nil, err
	}
	active := make(map[model.GlobalTraceLink]traceOrigins)
	for _, t := range targets {
		if l, ok := model.GlobalTraceLinkForTarget(t); ok {
			origins := active[l]
			if t.SourceHostID == l.A {
				origins.fromA = true
			} else {
				origins.fromB = true
			}
			active[l] = origins
		}
	}
	return active, nil
}

func (s *Service) globalTraceHosts(l model.GlobalTraceLink) (model.Host, model.Host, error) {
	a, err := s.Meta.GetHost(l.A)
	if err != nil {
		return model.Host{}, model.Host{}, err
	}
	b, err := s.Meta.GetHost(l.B)
	if err != nil {
		return model.Host{}, model.Host{}, err
	}
	if !globalTraceMember(*a) || !globalTraceMember(*b) {
		return model.Host{}, model.Host{}, fmt.Errorf("%w: 追踪需要两台在役的纳管节点", ErrBadRequest)
	}
	return *a, *b, nil
}

func (s *Service) globalTraceBlocked(a, b model.Host) string {
	if a.Status == model.HostStatusMaintenance || b.Status == model.HostStatusMaintenance {
		return "有节点正在维护，恢复后可继续采集"
	}
	if !s.Traces.TraceAgentOnline(a.ID) || !s.Traces.TraceAgentOnline(b.ID) {
		return "需要两端 Agent 同时在线，已保存的定时任务将在上线后继续"
	}
	return ""
}

func (s *Service) GetGlobalTraceHistory(ctx context.Context, caller Caller, req GlobalTraceQuery) (GlobalTraceHistory, error) {
	var out GlobalTraceHistory
	l, err := s.authorizeGlobalTrace(caller, model.ScopeReadOnly, req)
	if err != nil {
		return out, err
	}
	active, err := s.activeGlobalLinks()
	if err != nil {
		return out, err
	}
	a, b, err := s.globalTraceHosts(l)
	if err != nil {
		return out, err
	}
	cfg, err := s.Meta.GlobalTracePolicyForLink(l)
	if err != nil {
		return out, err
	}
	out.Selected = cfg.Selected
	out.Scheduled = cfg.Enabled && out.Selected
	out.IntervalHours = cfg.IntervalHours
	out.CanConfigure = s.AuthorizeGlobal(caller, model.ScopeAdminFull) == nil
	out.CanEditGeo = s.AuthorizeGlobal(caller, model.ScopeOpsStandard) == nil
	out.Source = s.globalTraceNode(ctx, a)
	out.Target = s.globalTraceNode(ctx, b)
	s.useTraceEgress(&out.Source, a, cfg.PublicEgressA)
	s.useTraceEgress(&out.Target, b, cfg.PublicEgressB)
	origins, exists := active[l]
	out.Protocol = cfg.Link.TraceProtocol()
	fwd, rev := globalTraceIssues(cfg.Link, a, b, out.Source, out.Target, origins)
	reason, warning := globalTraceAvailability(a, b, fwd, rev)
	out.Warning = warning
	switch {
	case !exists:
		out.Reason = "此地址族已没有启用的直连互测目标"
	case reason != "":
		out.Reason = reason
	case !out.Selected:
		out.Reason = "尚未选择这条链路。请在双向路由配置中勾选并保存。"
	default:
		out.Reason = s.globalTraceBlocked(a, b)
	}
	out.CanRun = out.Reason == "" && caller.CanOps()
	source := strings.TrimSpace(req.SourceHostID)
	target := strings.TrimSpace(req.TargetHostID)
	if source == l.B {
		out.Source, out.Target = out.Target, out.Source
	}
	out.SourcePort = currentTracePort(cfg.Link, out.Source)
	out.TargetPort = currentTracePort(cfg.Link, out.Target)
	// 先获取运行状态再读记录，避免最后一次轮询看到空闲且漏掉刚写入的结果。
	s.globalTraces.mu.Lock()
	_, out.Running = s.globalTraces.running[l]
	out.LastError = s.globalTraces.failures[l]
	s.globalTraces.mu.Unlock()
	// 在读取记录和标定之前取版本，避免并发清理后给旧数据标上新版本。
	out.HistoryRevision = s.Meta.GlobalTraceHistoryRevision()
	out.Items, out.NextCursor, err = s.Meta.ListGlobalTracePage(source, target, l.Family, req.Limit, req.Cursor)
	if err != nil {
		return out, err
	}
	if len(out.Items) > 0 {
		if overrides, err := s.Meta.GetIPGeoOverrideMap(); err == nil && len(overrides) > 0 {
			for i := range out.Items {
				r := &out.Items[i]
				r.Forward.Hops = model.ApplyIPGeoOverrides(r.Forward.Hops, overrides)
				r.Reverse.Hops = model.ApplyIPGeoOverrides(r.Reverse.Hops, overrides)
			}
		}
	}
	return out, nil
}

func (s *Service) RunGlobalTrace(caller Caller, req GlobalTraceQuery) (map[string]bool, error) {
	link, err := s.authorizeGlobalTrace(caller, model.ScopeOpsStandard, req)
	if err != nil {
		return nil, err
	}
	if req.Cursor != "" {
		return nil, fmt.Errorf("%w: 路由历史游标不能用于手动追踪", ErrBadRequest)
	}
	err = s.startGlobalTrace(context.Background(), link, time.Time{})
	if err != nil {
		return nil, err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.global.run", link.A, link.B+" "+link.Family, "ok")
	return map[string]bool{"accepted": true}, nil
}

const (
	globalTraceParallel = 4 // 最多四对同时采集，去回各一次 RPC
	globalTracePerNode  = 2
)

func (g *globalTraceState) busy(l model.GlobalTraceLink) error {
	if _, ok := g.running[l]; ok {
		return fmt.Errorf("%w: 这条链路正在追踪", ErrConflict)
	}
	if len(g.running) >= globalTraceParallel {
		return fmt.Errorf("%w: 正在采集其他链路，请稍后重试", ErrConflict)
	}
	for _, id := range []string{l.A, l.B} {
		n := 0
		for key := range g.running {
			if key.A == id || key.B == id {
				n++
			}
		}
		if n >= globalTracePerNode {
			return fmt.Errorf("%w: 节点已有多条链路正在采集，请稍后重试", ErrConflict)
		}
	}
	return nil
}

// startGlobalTrace 配置写入和任务登记共用一把锁。删除选择或暂停定时会取消已登记的相应任务。
func (s *Service) startGlobalTrace(parent context.Context, l model.GlobalTraceLink, scheduledAt time.Time) error {
	scheduled := !scheduledAt.IsZero()
	l = l.Key()
	g := &s.globalTraces
	g.mu.Lock()
	err := g.busy(l)
	g.mu.Unlock()
	if err != nil {
		return err
	}
	a, b, err := s.globalTraceHosts(l)
	if err != nil {
		return err
	}
	if reason := s.globalTraceBlocked(a, b); reason != "" {
		return fmt.Errorf("%w: %s", ErrBadRequest, reason)
	}
	// DNS 解析不持有任务锁。预览和采集共用入站选择与可用性判断，不把两端都未发包记作已完成。
	na, nb := s.globalTraceNode(parent, a), s.globalTraceNode(parent, b)
	if parent.Err() != nil {
		return parent.Err()
	}
	// 定时任务可能在队列中等候，按下发时的直连方向重新判断。
	active, err := s.activeGlobalLinks()
	if err != nil {
		return err
	}
	origins, ok := active[l]
	if !ok {
		return fmt.Errorf("%w: 此地址族没有启用的直连互测目标", ErrBadRequest)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.busy(l); err != nil {
		return err
	}
	cfg, err := s.Meta.GlobalTracePolicyForLink(l)
	if err != nil {
		return err
	}
	if !cfg.Selected || (scheduled && !cfg.Enabled) {
		return fmt.Errorf("%w: 请先在双向路由配置中启用这条链路", ErrBadRequest)
	}
	if scheduled && cfg.LastMS > scheduledAt.Add(-time.Duration(cfg.IntervalHours)*time.Hour).UnixMilli() {
		return nil
	}
	// 与任务登记共用锁内读取的最新策略，避免并发切换 NAT 选项仍向原地址发包。
	s.useTraceEgress(&na, a, cfg.PublicEgressA)
	s.useTraceEgress(&nb, b, cfg.PublicEgressB)
	fwd, rev := globalTraceIssues(cfg.Link, a, b, na, nb, origins)
	if reason, _ := globalTraceAvailability(a, b, fwd, rev); reason != "" {
		return fmt.Errorf("%w: %s", ErrBadRequest, reason)
	}
	if g.running == nil {
		g.running = make(map[model.GlobalTraceLink]globalTraceJob)
	}
	delete(g.failures, l)
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	g.running[l] = globalTraceJob{cancel: cancel, scheduled: scheduled}
	go func() {
		defer cancel()
		round := s.collectGlobalTrace(ctx, cfg.Link, a, b, na, nb, origins)
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.running, l)
		if errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		if ctx.Err() != nil {
			s.recordGlobalTraceError(l, "本轮采集超时，请重试", ctx.Err())
			return
		}
		if round.Forward.Status == "unavailable" && round.Reverse.Status == "unavailable" {
			if g.failures == nil {
				g.failures = make(map[model.GlobalTraceLink]string)
			}
			g.failures[l] = "两个方向均不可用，请确认端点及 Agent 状态"
			return
		}
		if err := s.Meta.InsertGlobalTrace(l, round); err != nil {
			s.recordGlobalTraceError(l, "本轮追踪结果未能保存，请重试", err)
		}
	}()
	return nil
}

func (s *Service) recordGlobalTraceError(l model.GlobalTraceLink, msg string, err error) {
	g := &s.globalTraces
	if g.failures == nil {
		g.failures = make(map[model.GlobalTraceLink]string)
	}
	g.failures[l] = msg
	log.Printf("[global-trace] %s/%s %s: %v", l.A, l.B, l.Family, err)
}

// traceIPv4Egress 在任务实际下发前重读当前会话，不使用表单或历史记录里的地址。
func (s *Service) traceIPv4Egress(ctx context.Context, hostID string, canProbe bool) string {
	gw := s.traceEgress
	if gw == nil || ctx.Err() != nil {
		return ""
	}
	if ip := publicTraceIPv4(gw.RemoteIP(hostID)); ip != "" {
		return ip
	}
	if ip := publicTraceIPv4(gw.RecentTraceIPv4Egress(hostID)); ip != "" {
		return ip
	}
	if !canProbe {
		return ""
	}
	ip, err := gw.ProbeTraceIPv4Egress(ctx, hostID, s.Cfg.AgentPublicAddr)
	if err != nil {
		return ""
	}
	return publicTraceIPv4(ip)
}

// currentTracePort 将覆盖值绑定到目的主机。默认端口始终取本轮入口，NAT 与普通入站共用规则。
func currentTracePort(l model.GlobalTraceLink, dst GlobalTraceNode) int {
	ep := dst.endpoint(l.Family)
	if l.Family == "ipv4" && ep.UsePublicEgress {
		return l.DestinationPort(dst.ID, ep.EgressPort)
	}
	ap, _ := netip.ParseAddrPort(ep.Inbound)
	return l.DestinationPort(dst.ID, int(ap.Port()))
}

func (s *Service) collectGlobalTrace(ctx context.Context, l model.GlobalTraceLink, a, b model.Host, na, nb GlobalTraceNode, origins traceOrigins) model.GlobalTraceRound {
	cfg := s.Traces.GetConfig()
	method := l.TraceProtocol()
	trace := func(src model.Host, dst GlobalTraceNode, configured bool) model.GlobalTraceDirection {
		if reason := globalTraceDirectionIssue(src, dst, l.Family, method, configured); reason != "" {
			return model.GlobalTraceDirection{Protocol: method, Status: "unavailable", Error: reason}
		}
		ep := dst.endpoint(l.Family)
		port := currentTracePort(l, dst)
		if l.Family == "ipv4" && ep.UsePublicEgress {
			ip := s.traceIPv4Egress(ctx, dst.ID, ep.canProbeEgress)
			if ip == "" {
				return model.GlobalTraceDirection{Protocol: method, Status: "unavailable", Error: "未观测到该节点的公网 IPv4 出口，请检查节点至控制端的 IPv4 连通性"}
			}
			direction := s.Traces.TraceGlobalDirection(ctx, src, ip, port, l.Family, method, cfg)
			direction.UsedPublicEgress = true
			return direction
		}
		ap, err := netip.ParseAddrPort(ep.Inbound)
		if err != nil || ap.Addr().Unmap().Is6() != (l.Family == "ipv6") {
			return model.GlobalTraceDirection{Protocol: method, Status: "unavailable", Error: "对端入口无法解析为指定地址族"}
		}
		return s.Traces.TraceGlobalDirection(ctx, src, ap.Addr().String(), port, l.Family, method, cfg)
	}
	round := model.GlobalTraceRound{CollectedAt: time.Now().UTC()}
	var wg sync.WaitGroup
	wg.Go(func() { round.Forward = trace(a, nb, origins.fromA) })
	wg.Go(func() { round.Reverse = trace(b, na, origins.fromB) })
	wg.Wait()
	return round
}

func (s *Service) dispatchDueGlobalTraces(ctx context.Context, now time.Time) error {
	due, err := s.Meta.DueGlobalTraces(now)
	if err != nil || len(due) == 0 {
		return err
	}
	active, err := s.activeGlobalLinks()
	if err != nil {
		return err
	}
	for _, l := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, ok := active[l]; !ok {
			continue
		}
		err = s.startGlobalTrace(ctx, l, now)
		if err != nil && !errors.Is(err, ErrBadRequest) && !errors.Is(err, ErrConflict) {
			return err
		}
	}
	return nil
}

func (s *Service) StartGlobalTraceLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	var nextPurge time.Time
	for {
		select {
		case <-ctx.Done():
			s.globalTraces.mu.Lock()
			for _, job := range s.globalTraces.running {
				job.cancel()
			}
			s.globalTraces.mu.Unlock()
			return
		case now := <-ticker.C:
			if now.After(nextPurge) {
				cutoff := now.AddDate(0, 0, -s.Traces.GetConfig().KeepDays)
				if err := s.Meta.PurgeGlobalTracesBefore(cutoff); err != nil {
					log.Printf("[global-trace] retention: %v", err)
				}
				nextPurge = now.Add(6 * time.Hour)
			}
			if err := s.dispatchDueGlobalTraces(ctx, now); err != nil && ctx.Err() == nil {
				log.Printf("[global-trace] schedule: %v", err)
			}
		}
	}
}
