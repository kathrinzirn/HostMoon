package domain

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

// 旧模板没有来源字段，同时匹配旧版自动生成的名称和域名结构，保护手工添加的四网目标。
func managedChinaTarget(old model.NetProbeTarget, def geo.ChinaISPTarget) bool {
	if old.FromChinaTemplate {
		return true
	}
	if !old.LegacyProbe {
		return false
	}
	prefix := def.Family + "." + strings.ToLower(def.IATA) + "-" + strings.TrimPrefix(def.ASN, "AS") + "."
	return old.Name == def.Name && old.Region == "CN" && strings.HasPrefix(old.TargetAddr, prefix)
}

// 容量预览与实际下发共享差异计算。开关 ICMP 时只补已应用的 TCP 目标，不顺带更新模板。
func chinaTemplateChanges(h *model.Host, existing []model.NetProbeTarget, cfg model.NetworkProbeSettings, onlyAddICMP bool) (add, update []model.NetProbeTarget, remove []string) {
	if !cfg.ChinaISPConfigured {
		return nil, nil, nil
	}
	type slot struct{ iata, isp, family string }
	type pair struct{ tcp, icmp *model.NetProbeTarget }
	desired := make(map[slot]geo.ChinaISPTarget, len(cfg.ChinaISPTargets))
	for _, t := range cfg.ChinaISPTargets {
		desired[slot{t.IATA, t.ISP, t.Family}] = t
	}
	managed := make(map[slot]pair)
	manual := make(map[slot]bool)
	manualAddr := make(map[string]bool)
	for i := range existing {
		old := &existing[i]
		if old.Protocol != model.ProbeTCP && old.Protocol != model.ProbeICMP {
			continue
		}
		key := slot{old.IATA, old.ISP, old.AddressFamily}
		def, keep := desired[key]
		if old.Category == "china_isp" && old.TargetHostID == "" && old.RouteMode != model.RouteRelay {
			// 仅明确标记为模板托管的目标允许撤回。旧库未标记项须先由显式应用认领。
			if !keep && old.FromChinaTemplate {
				if !onlyAddICMP {
					remove = append(remove, old.ID)
				}
				continue
			}
			if keep && managedChinaTarget(*old, def) {
				p := managed[key]
				if old.Protocol == model.ProbeTCP {
					p.tcp = old
				} else {
					p.icmp = old
				}
				managed[key] = p
				continue
			}
			manual[key] = true
		}
		manualAddr[old.AddressFamily+"|"+strings.ToLower(strings.TrimSuffix(old.TargetAddr, "."))] = true
	}

	caps := h.Capabilities
	unknown := caps.AgentVersion == "" && caps.OS == ""
	for _, t := range cfg.ChinaISPTargets {
		key := slot{t.IATA, t.ISP, t.Family}
		if manual[key] || manualAddr[t.Family+"|"+t.Address] {
			continue
		}
		p := managed[key]
		if onlyAddICMP && (p.tcp == nil || !p.tcp.Enabled || p.tcp.TargetAddr != t.Address) {
			continue
		}
		target := model.NetProbeTarget{
			FromChinaTemplate: true, Name: t.Name, SourceHostID: h.ID, TargetAddr: t.Address, TargetPort: t.TCPPort, Protocol: model.ProbeTCP,
			AddressFamily: t.Family, RouteMode: model.RouteDirect, Category: "china_isp", Region: "CN", IATA: t.IATA, ISP: t.ISP,
			SendIntervalSec: 10, ReportPeriodSec: 30, PacketsPerRound: 10, TimeoutMs: 900, Enabled: true,
		}
		apply := func(old *model.NetProbeTarget) {
			if old == nil {
				add = append(add, target)
			} else if !onlyAddICMP && (!old.FromChinaTemplate || old.TargetAddr != target.TargetAddr || old.TargetPort != target.TargetPort) {
				next := *old
				next.TargetAddr, next.TargetPort, next.FromChinaTemplate = target.TargetAddr, target.TargetPort, true
				update = append(update, next)
			}
		}
		if !onlyAddICMP {
			apply(p.tcp)
		}
		allowed := unknown || (t.Family == "ipv6" && caps.ICMPv6OK) || (t.Family == "ipv4" && caps.ICMPv4OK)
		if p.icmp != nil || (cfg.ChinaISPICMPEnabled && allowed) {
			target.Protocol, target.TargetPort, target.TimeoutMs = model.ProbeICMP, 0, 1500
			if p.tcp != nil {
				target.Enabled = p.tcp.Enabled
			}
			apply(p.icmp)
		}
	}
	return add, update, remove
}

type probeCapacity struct {
	Targets int `json:"targets"`
	At100ms int `json:"at_100ms"`
	At200ms int `json:"at_200ms"`
}

func estimateProbeCapacity(targets []model.NetProbeTarget, icmp bool) probeCapacity {
	count := 0
	var at100, at200 float64
	for _, t := range targets {
		if !t.Enabled || t.RouteMode == model.RouteRelay || (!icmp && model.IsChinaISPICMPTarget(t)) {
			continue
		}
		count++
		packets, interval := t.PacketsPerRound, t.SendIntervalSec
		if packets <= 0 {
			packets = 5
		}
		if interval <= 0 {
			interval = 15
		}
		gaps := float64(packets-1) * model.ProbeGap(t.Protocol, packets).Seconds()
		// TLS 另计 TCP 建连和 TLS 握手各一次往返，忽略 DNS 与重试。
		if t.Protocol == model.ProbeTLS {
			packets += 2
		}
		at100 += (gaps + float64(packets)*0.1) / float64(interval)
		at200 += (gaps + float64(packets)*0.2) / float64(interval)
	}
	return probeCapacity{count, int(math.Ceil(at100)), int(math.Ceil(at200))}
}

type probeScheduleView struct {
	SourceHostID      string               `json:"source_host_id"`
	Current           probeCapacity        `json:"current"`
	WithChinaTemplate probeCapacity        `json:"with_china_template"`
	ConcurrencyLimit  int                  `json:"concurrency_limit"`
	Live              *model.ProbeSchedule `json:"live"`
}

// NetworkTargets 供管理端和 MCP 共用，旧调用仍然返回目标数组。
func (s *Service) NetworkTargets(caller Caller, source string, includeSchedule bool) (any, error) {
	if includeSchedule && source == "" {
		return nil, fmt.Errorf("%w: 查询调度需指定 source_host_id", ErrBadRequest)
	}
	if err := s.Authorize(caller, model.ScopeReadOnly, source); err != nil {
		return nil, err
	}
	list, err := s.Meta.ListNetProbeTargets(source)
	if err != nil {
		return nil, err
	}
	if source == "" && caller.IsHostScoped() {
		list = slices.DeleteFunc(list, func(t model.NetProbeTarget) bool {
			return s.Authorize(caller, model.ScopeReadOnly, t.SourceHostID) != nil
		})
	}
	if !includeSchedule {
		return list, nil
	}
	h, err := s.Meta.GetHost(source)
	if err != nil {
		return nil, err
	}
	cfg, err := s.Meta.GetNetworkProbeSettings()
	if err != nil {
		return nil, err
	}
	icmp := cfg.ChinaISPICMPEnabled
	add, _, remove := chinaTemplateChanges(h, list, cfg, false)
	planned := list
	if len(remove) > 0 {
		removed := make(map[string]bool, len(remove))
		for _, id := range remove {
			removed[id] = true
		}
		planned = slices.DeleteFunc(slices.Clone(list), func(t model.NetProbeTarget) bool { return removed[t.ID] })
	}
	plan := probeScheduleView{
		SourceHostID:      source,
		Current:           estimateProbeCapacity(list, icmp),
		WithChinaTemplate: estimateProbeCapacity(append(planned, add...), icmp),
	}
	switch {
	case h.Capabilities.AdaptiveNetProbes:
		plan.ConcurrencyLimit = model.ProbeMaxConcurrency
	case h.Capabilities.ScheduledNetProbes:
		plan.ConcurrencyLimit = model.ProbeBaseConcurrency
	}
	if s.GW != nil {
		plan.Live = s.GW.ProbeSchedule(source)
	}
	return map[string]any{"targets": list, "schedule": plan}, nil
}
