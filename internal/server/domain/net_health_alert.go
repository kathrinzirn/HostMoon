package domain

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"hostmoon/internal/server/alerting"
	"hostmoon/pkg/model"
)

const (
	netHealthAlertInitialDelay = 20 * time.Second
	netHealthAlertInterval     = 60 * time.Second
	netHealthAlertWindowMs     = 6 * 3600 * 1000
)

func netHealthGroupsForAlert(ov *NetworkOverviewResp, includeElevated bool) []model.NetHealthGroupDTO {
	if ov == nil {
		return nil
	}
	if !includeElevated || len(ov.elevatedHealthGroups) == 0 {
		return ov.HealthGroups
	}
	out := make([]model.NetHealthGroupDTO, 0, len(ov.HealthGroups)+len(ov.elevatedHealthGroups))
	out = append(out, ov.HealthGroups...)
	out = append(out, ov.elevatedHealthGroups...)
	return out
}

func (s *Service) previewNetHealthGroups(hostID, protocol string) ([]model.NetHealthGroupDTO, bool, error) {
	if s == nil {
		return nil, true, nil
	}
	fromMs, toMs := alignRelativeWindow15s(time.Now().UTC().UnixMilli(), netHealthAlertWindowMs)
	ov, err := s.GetNetworkOverview(hostID, protocol, "", fromMs, toMs)
	if err != nil {
		return nil, true, err
	}
	return netHealthGroupsForAlert(ov, true), ov.AnomalyPremiumThreeISPOnly, nil
}

// StartNetHealthAlertWatcher 启动网络性能降级告警周期评估协程：
// 启动后延迟 20 秒首次评估，之后每 60 秒执行一轮，直接复用 GetNetworkOverview 缓存与告警引擎的持久化投递逻辑。
func (s *Service) StartNetHealthAlertWatcher(ctx context.Context) {
	if s == nil {
		return
	}
	initTimer := time.NewTimer(netHealthAlertInitialDelay)
	defer initTimer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-initTimer.C:
	}
	s.RunNetHealthAlertSweep(time.Now().UTC())

	tk := time.NewTicker(netHealthAlertInterval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tk.C:
			s.RunNetHealthAlertSweep(now.UTC())
		}
	}
}

// RunNetHealthAlertSweep 执行单轮全舰队网络性能降级告警评估（无启用规则时仅清理残留内存 pending 状态并立即返回，零额外 DB 查询）。
func (s *Service) RunNetHealthAlertSweep(now time.Time) {
	if s == nil || s.Meta == nil || s.Alerts == nil {
		return
	}
	rules, err := s.Meta.ListAlertRules()
	if err != nil {
		return
	}
	type ruleEntry struct {
		rule   model.AlertRule
		protos []string
	}
	var active []ruleEntry
	enabledIDs := make(map[string]struct{})
	protoSet := make(map[string]struct{})
	needElevated := false
	for _, r := range rules {
		if !r.Enabled || r.Kind != model.AlertNetHealthDegraded {
			continue
		}
		ps := alerting.NetHealthRuleProtocols(r)
		active = append(active, ruleEntry{rule: r, protos: ps})
		enabledIDs[r.ID] = struct{}{}
		for _, p := range ps {
			protoSet[p] = struct{}{}
		}
		if alerting.NetHealthMinLevel(r.Threshold) <= 1 {
			needElevated = true
		}
	}
	if len(active) == 0 {
		s.Alerts.ClearNetHealthPending()
		return
	}
	s.Alerts.ClearDisabledNetHealthPending(enabledIDs)

	protos := make([]string, 0, len(protoSet))
	for p := range protoSet {
		protos = append(protos, p)
	}
	sort.Slice(protos, func(i, j int) bool {
		if protos[i] == "tcp" {
			return true
		}
		if protos[j] == "tcp" {
			return false
		}
		return protos[i] < protos[j]
	})

	hosts, err := s.Meta.ListHosts()
	if err != nil || len(hosts) == 0 {
		return
	}
	hostMap := make(map[string]model.Host, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
	}
	allTargets, _ := s.Meta.ListNetProbeTargets("")
	if now.IsZero() {
		now = time.Now().UTC()
	}
	fromMs, toMs := alignRelativeWindow15s(now.UTC().UnixMilli(), netHealthAlertWindowMs)

	type hostSweepJob struct {
		host               model.Host
		matchedProtos      []string
		groupsByProto      [][]model.NetHealthGroupDTO
		anomalyPremiumOnly bool
		ready              bool
	}
	jobs := make([]hostSweepJob, 0, len(hosts))
	for _, h := range hosts {
		if h.Kind != model.HostKindAgent || !h.Modules.NetProbe ||
			h.Status == model.HostStatusMaintenance || h.Status == model.HostStatusRetired {
			continue
		}
		if s.GW != nil && !s.GW.IsOnline(h.ID) {
			continue
		}
		var matchedProtos []string
		for _, proto := range protos {
			for _, re := range active {
				if slices.Contains(re.protos, proto) && alerting.RuleMatchesHost(re.rule, h) {
					matchedProtos = append(matchedProtos, proto)
					break
				}
			}
		}
		if len(matchedProtos) == 0 {
			continue
		}
		jobs = append(jobs, hostSweepJob{
			host:          h,
			matchedProtos: matchedProtos,
			groupsByProto: make([][]model.NetHealthGroupDTO, len(matchedProtos)),
		})
	}
	if len(jobs) == 0 {
		return
	}

	runBounded(len(jobs), 6, func(i int) {
		job := &jobs[i]
		ov, oerr := s.getNetworkOverviewInternal(nil, job.host.ID, "", "", fromMs, toMs, hostMap, allTargets)
		if oerr != nil || ov == nil {
			return
		}
		job.anomalyPremiumOnly = ov.AnomalyPremiumThreeISPOnly
		for pi, proto := range job.matchedProtos {
			var sub []healthGroupMember
			for _, m := range ov.healthGroupMembers {
				if strings.EqualFold(string(m.Protocol), proto) {
					sub = append(sub, m)
				}
			}
			groups := BuildNetHealthGroups(sub)
			if needElevated {
				if elev := buildElevatedNetHealthGroups(sub); len(elev) > 0 {
					merged := make([]model.NetHealthGroupDTO, 0, len(groups)+len(elev))
					merged = append(merged, groups...)
					merged = append(merged, elev...)
					groups = merged
				}
			}
			job.groupsByProto[pi] = groups
		}
		job.ready = true
	})

	for i := range jobs {
		job := &jobs[i]
		if !job.ready {
			continue
		}
		for pi, proto := range job.matchedProtos {
			s.Alerts.EvaluateNetHealthGroups(job.host, proto, job.groupsByProto[pi], job.anomalyPremiumOnly)
		}
	}
}
