package domain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

// RelayRouteEvaluation 描述任意节点对经指定中继节点 C 时的当前协议评估结果与直连/中继参考延迟。
type RelayRouteEvaluation struct {
	HostAID                 string                 `json:"host_a_id"`
	HostBID                 string                 `json:"host_b_id"`
	RelayHostID             string                 `json:"relay_host_id"`
	SegmentAEffectiveFamily model.TransferIPFamily `json:"segment_a_effective_family,omitempty"` // hostA ↔ relay 当前评估协议族
	SegmentBEffectiveFamily model.TransferIPFamily `json:"segment_b_effective_family,omitempty"` // hostB ↔ relay 当前评估协议族
	DirectMs                float64                `json:"direct_ms,omitempty"`
	RelayMs                 float64                `json:"relay_ms,omitempty"`
	SegmentAMs              float64                `json:"segment_a_ms,omitempty"`
	SegmentBMs              float64                `json:"segment_b_ms,omitempty"`
}

func (s *Service) evaluateRelayHosts(
	ctx context.Context,
	ha, hb, hr model.Host,
	segAPolicy, segBPolicy model.TransferIPFamily,
) RelayRouteEvaluation {
	ev := RelayRouteEvaluation{
		HostAID:     ha.ID,
		HostBID:     hb.ID,
		RelayHostID: hr.ID,
	}
	if s.Sched != nil {
		if decA, err := s.Sched.SelectTransferLink(ctx, ha, hr, segAPolicy); err == nil &&
			(decA.Family == model.TransferIPv4 || decA.Family == model.TransferIPv6) {
			ev.SegmentAEffectiveFamily = decA.Family
		}
		if decB, err := s.Sched.SelectTransferLink(ctx, hb, hr, segBPolicy); err == nil &&
			(decB.Family == model.TransferIPv4 || decB.Family == model.TransferIPv6) {
			ev.SegmentBEffectiveFamily = decB.Family
		}

		effA := ev.SegmentAEffectiveFamily
		if effA == "" {
			effA = segAPolicy
		}
		effB := ev.SegmentBEffectiveFamily
		if effB == "" {
			effB = segBPolicy
		}

		if rttA, ok := s.Sched.EstimatePairRTTMs(ctx, ha, hr, effA); ok {
			ev.SegmentAMs = rttA
		}
		if rttB, ok := s.Sched.EstimatePairRTTMs(ctx, hb, hr, effB); ok {
			ev.SegmentBMs = rttB
		}
	}

	// 直连延迟：优先采用近期实测缓存，其次读取监控质量快照
	if ms, _, ok := s.getDiagDirectLatency(ha.ID, hb.ID); ok {
		ev.DirectMs = ms
	} else if s.Sched != nil {
		if ms, ok := s.Sched.EstimatePairRTTMs(ctx, ha, hb, model.TransferIPAuto); ok {
			ev.DirectMs = ms
		}
	}

	// 中继后延迟：优先采用近期端到端实测缓存，其次采用两段监控延迟之和
	if ms, ok := s.getDiagRelayLatency(ha.ID, hb.ID, hr.ID, segAPolicy, segBPolicy); ok {
		ev.RelayMs = ms
	} else if ev.SegmentAMs > 0 && ev.SegmentBMs > 0 {
		ev.RelayMs = round2(ev.SegmentAMs + ev.SegmentBMs)
	}
	return ev
}

// EvaluateRelayRoute 实时评估 (hostA, hostB) 经中继 relayHostID 时 Auto 选用的 IPv4/IPv6 与延迟参考（供中继设置弹窗实时预览）。
func (s *Service) EvaluateRelayRoute(
	ctx context.Context,
	caller Caller,
	hostA, hostB, relayHostID string,
	segAFam, segBFam model.TransferIPFamily,
) (*RelayRouteEvaluation, error) {
	hostA = strings.TrimSpace(hostA)
	hostB = strings.TrimSpace(hostB)
	relayHostID = strings.TrimSpace(relayHostID)
	if hostA == "" || hostB == "" || relayHostID == "" {
		return nil, errors.New("host_a_id, host_b_id and relay_host_id are required")
	}
	if err := s.Authorize(caller, model.ScopeReadOnly, hostA, hostB, relayHostID); err != nil {
		return nil, err
	}
	ha, err := s.Meta.GetHost(hostA)
	if err != nil {
		return nil, err
	}
	hb, err := s.Meta.GetHost(hostB)
	if err != nil {
		return nil, err
	}
	hr, err := s.Meta.GetHost(relayHostID)
	if err != nil {
		return nil, err
	}
	pA, okA := model.NormalizeTransferIPFamily(segAFam)
	if !okA {
		pA = model.TransferIPAuto
	}
	pB, okB := model.NormalizeTransferIPFamily(segBFam)
	if !okB {
		pB = model.TransferIPAuto
	}
	evalCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ev := s.evaluateRelayHosts(evalCtx, *ha, *hb, *hr, pA, pB)
	return &ev, nil
}

// ListRelayRouteRules 返回所有全局路径中继规则，并补齐节点名称、三字码、在线状态、Auto 实际协议评估与直连/中继延迟。
func (s *Service) ListRelayRouteRules(caller Caller) ([]model.RelayRouteRule, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	rules, err := s.Meta.ListRelayRouteRules()
	if err != nil {
		return nil, err
	}
	hosts, _ := s.Meta.ListHosts()
	hostMap := make(map[string]model.Host, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
	}
	evalCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	type relayEvalKey struct {
		hostAID string
		hostBID string
		relayID string
		segAFam model.TransferIPFamily
		segBFam model.TransferIPFamily
	}
	type relayEvalJob struct {
		ha      model.Host
		hb      model.Host
		hr      model.Host
		segAFam model.TransferIPFamily
		segBFam model.TransferIPFamily
		res     RelayRouteEvaluation
	}
	out := make([]model.RelayRouteRule, 0, len(rules))
	jobIndexByKey := make(map[relayEvalKey]int, len(rules))
	jobs := make([]relayEvalJob, 0, len(rules))
	outJobIdx := make([]int, 0, len(rules))
	for _, r := range rules {
		ha, okA := hostMap[r.HostAID]
		hb, okB := hostMap[r.HostBID]
		hr, okR := hostMap[r.RelayHostID]
		if caller.IsHostScoped() {
			if !okA || !okB || !okR || !caller.CanAccessHost(ha) || !caller.CanAccessHost(hb) || !caller.CanAccessHost(hr) {
				continue
			}
		}
		if okA {
			r.HostAName = ha.Name
			r.HostAIATA = ha.IATA
		}
		if okB {
			r.HostBName = hb.Name
			r.HostBIATA = hb.IATA
		}
		if okR {
			r.RelayName = hr.Name
			r.RelayIATA = hr.IATA
			r.RelayOnline = s.GW != nil && s.GW.IsOnline(hr.ID)
		}
		if f, ok := model.NormalizeTransferIPFamily(r.SegmentAFamily); ok {
			r.SegmentAFamily = f
		} else {
			r.SegmentAFamily = model.TransferIPAuto
		}
		if f, ok := model.NormalizeTransferIPFamily(r.SegmentBFamily); ok {
			r.SegmentBFamily = f
		} else {
			r.SegmentBFamily = model.TransferIPAuto
		}
		jIdx := -1
		if okA && okB && okR {
			ek := relayEvalKey{
				hostAID: ha.ID,
				hostBID: hb.ID,
				relayID: hr.ID,
				segAFam: r.SegmentAFamily,
				segBFam: r.SegmentBFamily,
			}
			var exists bool
			if jIdx, exists = jobIndexByKey[ek]; !exists {
				jIdx = len(jobs)
				jobIndexByKey[ek] = jIdx
				jobs = append(jobs, relayEvalJob{
					ha:      ha,
					hb:      hb,
					hr:      hr,
					segAFam: r.SegmentAFamily,
					segBFam: r.SegmentBFamily,
				})
			}
		}
		out = append(out, r)
		outJobIdx = append(outJobIdx, jIdx)
	}
	runBounded(len(jobs), 8, func(i int) {
		j := &jobs[i]
		j.res = s.evaluateRelayHosts(evalCtx, j.ha, j.hb, j.hr, j.segAFam, j.segBFam)
	})
	for i, jIdx := range outJobIdx {
		if jIdx < 0 {
			continue
		}
		ev := jobs[jIdx].res
		out[i].SegmentAEffectiveFamily = ev.SegmentAEffectiveFamily
		out[i].SegmentBEffectiveFamily = ev.SegmentBEffectiveFamily
		out[i].DirectMs = ev.DirectMs
		out[i].RelayMs = ev.RelayMs
		out[i].SegmentAMs = ev.SegmentAMs
		out[i].SegmentBMs = ev.SegmentBMs
	}
	return out, nil
}

// SetRelayRouteRuleWithOptions 为节点对 (hostA, hostB) 设置或更新全局唯一单跳中继节点 C（G5 锁内原子校验+旧/新三端鉴权+落库）。
// 指针参数 segAOpt/segBOpt 精确区分“旧客户端省略字段（更新时保留该物理端点原值，新建默认 auto）”与“显式传 auto（重置为 auto）”。
func (s *Service) SetRelayRouteRuleWithOptions(caller Caller, hostA, hostB, relayHostID string, segAOpt, segBOpt *model.TransferIPFamily) (*model.RelayRouteRule, error) {
	hostA = strings.TrimSpace(hostA)
	hostB = strings.TrimSpace(hostB)
	relayHostID = strings.TrimSpace(relayHostID)
	var (
		hasSegA, hasSegB bool
		segAFam          = model.TransferIPAuto
		segBFam          = model.TransferIPAuto
	)
	if segAOpt != nil {
		f, ok := model.NormalizeTransferIPFamily(model.TransferIPFamily(strings.ToLower(strings.TrimSpace(string(*segAOpt)))))
		if !ok {
			return nil, fmt.Errorf("第一段链路协议 %q 无效（仅支持 auto / ipv4 / ipv6）", *segAOpt)
		}
		segAFam = f
		hasSegA = true
	}
	if segBOpt != nil {
		f, ok := model.NormalizeTransferIPFamily(model.TransferIPFamily(strings.ToLower(strings.TrimSpace(string(*segBOpt)))))
		if !ok {
			return nil, fmt.Errorf("第二段链路协议 %q 无效（仅支持 auto / ipv4 / ipv6）", *segBOpt)
		}
		segBFam = f
		hasSegB = true
	}
	if hostA == "" || hostB == "" {
		return nil, errors.New("请指定路径两端节点")
	}
	if hostA == hostB {
		return nil, errors.New("路径两端不能是同一节点")
	}
	if relayHostID == "" {
		return nil, errors.New("请选择中继节点")
	}
	if relayHostID == hostA || relayHostID == hostB {
		return nil, errors.New("中继节点不能与路径起止节点相同")
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard, hostA, hostB, relayHostID); err != nil {
		return nil, err
	}

	ha, err := s.Meta.GetHost(hostA)
	if err != nil {
		return nil, fmt.Errorf("未找到节点 %s: %w", hostA, err)
	}
	hb, err := s.Meta.GetHost(hostB)
	if err != nil {
		return nil, fmt.Errorf("未找到节点 %s: %w", hostB, err)
	}
	hr, err := s.Meta.GetHost(relayHostID)
	if err != nil {
		return nil, fmt.Errorf("未找到中继节点 %s: %w", relayHostID, err)
	}
	if !hr.Inbound.Enabled || !hr.Inbound.RelayCapable {
		return nil, fmt.Errorf("节点「%s」未开启入站中继能力，无法设为中继节点", hr.Name)
	}

	// G5：在同一互斥锁内完成「读取现有规则 → 若替换旧中继同步鉴权旧中继 → 单跳拓扑校验 → 落库」，消除并发写绕过单跳与 TOCTOU
	s.relayMu.Lock()
	defer s.relayMu.Unlock()

	a, b := model.CanonicalHostPair(hostA, hostB)
	existing, err := s.Meta.ListRelayRouteRules()
	if err != nil {
		return nil, err
	}
	var prevRule *model.RelayRouteRule
	for i := range existing {
		r := existing[i]
		if !r.Enabled {
			continue
		}
		ra, rb := model.CanonicalHostPair(r.HostAID, r.HostBID)
		if ra == a && rb == b {
			cp := r
			prevRule = &cp
			// 替换同一节点对的中继时，调用方也必须对被替换的旧中继拥有操作权限
			if r.RelayHostID != "" && r.RelayHostID != relayHostID {
				if err := s.Authorize(caller, model.ScopeOpsStandard, r.RelayHostID); err != nil {
					return nil, err
				}
			}
			continue
		}
		// 1) 新中继拆出的子段 (A, C) 或 (C, B) 本身已有中继 -> 禁止多级嵌套中继
		ac1, ac2 := model.CanonicalHostPair(a, relayHostID)
		cb1, cb2 := model.CanonicalHostPair(relayHostID, b)
		if (ra == ac1 && rb == ac2) || (ra == cb1 && rb == cb2) {
			return nil, fmt.Errorf("子路径已配置其他中继，不允许叠加多级中继")
		}
		// 2) 当前目标路径 (A, B) 本身正被其他已生效中继路径当作子段使用 (X->A->B 或 A->B->Y) -> 禁止对已中继子段叠加中继
		r1a, r1b := model.CanonicalHostPair(ra, r.RelayHostID)
		r2a, r2b := model.CanonicalHostPair(rb, r.RelayHostID)
		if (a == r1a && b == r1b) || (a == r2a && b == r2b) {
			return nil, fmt.Errorf("该连线已是其他中继路径的组成部分，不允许再叠加中继")
		}
	}

	// 旧客户端更新已有规则若省略段协议字段，保留对应物理端点原策略（显式传 auto 才重置）
	if prevRule != nil {
		if !hasSegA {
			segAFam = prevRule.FamilyForHost(hostA)
		}
		if !hasSegB {
			segBFam = prevRule.FamilyForHost(hostB)
		}
	}

	saved, err := s.Meta.SaveRelayRouteRule(model.RelayRouteRule{
		HostAID:        hostA,
		HostBID:        hostB,
		RelayHostID:    relayHostID,
		SegmentAFamily: segAFam,
		SegmentBFamily: segBFam,
		Enabled:        true,
	})
	if err != nil {
		return nil, err
	}
	if ha.ID == a {
		saved.HostAName, saved.HostAIATA = ha.Name, ha.IATA
		saved.HostBName, saved.HostBIATA = hb.Name, hb.IATA
	} else {
		saved.HostAName, saved.HostAIATA = hb.Name, hb.IATA
		saved.HostBName, saved.HostBIATA = ha.Name, ha.IATA
	}
	saved.RelayName = hr.Name
	saved.RelayIATA = hr.IATA
	saved.RelayOnline = s.GW != nil && s.GW.IsOnline(hr.ID)

	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "network.relay_route.set", saved.ID,
		fmt.Sprintf("%s(%s) <-> %s(%s) via %s(%s) [%s<->relay=%s %s<->relay=%s]",
			saved.HostAID, saved.HostAName, saved.HostBID, saved.HostBName, hr.ID, hr.Name,
			saved.HostAID, saved.SegmentAFamily, saved.HostBID, saved.SegmentBFamily), "ok")
	return saved, nil
}

// DeleteRelayRouteRule 删除全局中继规则，恢复节点对默认直连（在锁内唯一解析目标规则、按实际 A/B/C 三端鉴权并删除同一版本，P1-09 / G5）。
func (s *Service) DeleteRelayRouteRule(caller Caller, id, hostA, hostB string) error {
	id = strings.TrimSpace(id)
	hostA = strings.TrimSpace(hostA)
	hostB = strings.TrimSpace(hostB)

	if id == "" && (hostA == "" || hostB == "") {
		return errors.New("请提供有效的规则 ID 或路径起止节点")
	}
	if id != "" && hostA != "" && hostB != "" {
		a, b := model.CanonicalHostPair(hostA, hostB)
		if id != model.RelayRuleID(a, b) {
			return errors.New("规则 ID 与起止节点不匹配，拒绝删除")
		}
	}

	s.relayMu.Lock()
	defer s.relayMu.Unlock()

	rules, err := s.Meta.ListRelayRouteRules()
	if err != nil {
		return err
	}

	var byID, byPair *model.RelayRouteRule
	if id != "" {
		for i := range rules {
			if rules[i].ID == id {
				cp := rules[i]
				byID = &cp
				break
			}
		}
	}
	if hostA != "" && hostB != "" {
		a, b := model.CanonicalHostPair(hostA, hostB)
		for i := range rules {
			ra, rb := model.CanonicalHostPair(rules[i].HostAID, rules[i].HostBID)
			if ra == a && rb == b {
				cp := rules[i]
				byPair = &cp
				break
			}
		}
	}

	target := byID
	if target == nil {
		target = byPair
	}
	if target == nil {
		// 规则不存在时仍需校验操作者权限，避免无权探测
		if hostA != "" && hostB != "" {
			if err := s.Authorize(caller, model.ScopeOpsStandard, hostA, hostB); err != nil {
				return err
			}
		} else if err := s.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			return err
		}
		return nil
	}

	if err := s.Authorize(caller, model.ScopeOpsStandard, target.HostAID, target.HostBID, target.RelayHostID); err != nil {
		return err
	}
	if _, err := s.Meta.DeleteRelayRouteRuleByID(target.ID); err != nil {
		return err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "network.relay_route.delete", target.ID,
		fmt.Sprintf("%s <-> %s via %s [%s<->relay=%s %s<->relay=%s] -> direct",
			target.HostAID, target.HostBID, target.RelayHostID,
			target.HostAID, target.FamilyForHost(target.HostAID),
			target.HostBID, target.FamilyForHost(target.HostBID)), "ok")
	return nil
}
