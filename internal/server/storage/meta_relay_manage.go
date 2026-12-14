package storage

import (
	"errors"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

// SaveRelayRouteRule 新增或更新节点对的全局中继规则（每对节点仅允许一条生效规则，写操作互斥防并发丢规则）。
func (m *MetaStore) SaveRelayRouteRule(in model.RelayRouteRule) (*model.RelayRouteRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rawA, rawB := strings.TrimSpace(in.HostAID), strings.TrimSpace(in.HostBID)
	a, b := model.CanonicalHostPair(rawA, rawB)
	segA, okA := model.NormalizeTransferIPFamily(in.SegmentAFamily)
	if !okA {
		segA = model.TransferIPAuto
	}
	segB, okB := model.NormalizeTransferIPFamily(in.SegmentBFamily)
	if !okB {
		segB = model.TransferIPAuto
	}
	// 若 (rawA, rawB) 规范化排序后发生了对调，同步对调两段协议策略，确保每段精准绑定其物理端点
	if rawA != a {
		segA, segB = segB, segA
	}
	now := time.Now().UTC()
	rules, err := m.ListRelayRouteRules()
	if err != nil {
		return nil, err
	}
	id := model.RelayRuleID(a, b)
	saved := model.RelayRouteRule{
		ID:             id,
		HostAID:        a,
		HostBID:        b,
		RelayHostID:    strings.TrimSpace(in.RelayHostID),
		SegmentAFamily: segA,
		SegmentBFamily: segB,
		Enabled:        in.Enabled,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	replaced := false
	for i := range rules {
		ra, rb := model.CanonicalHostPair(rules[i].HostAID, rules[i].HostBID)
		if ra == a && rb == b {
			if !rules[i].CreatedAt.IsZero() {
				saved.CreatedAt = rules[i].CreatedAt
			}
			rules[i] = saved
			replaced = true
			break
		}
	}
	if !replaced {
		rules = append(rules, saved)
	}
	if err := m.SetSetting(settingKeyGlobalRelayRoutes, rules); err != nil {
		return nil, err
	}
	return &saved, nil
}

// DeleteRelayRouteRuleByID 严格仅按唯一规则 ID 删除单条全局中继规则，绝不产生 OR 匹配误删（P1-09）。
func (m *MetaStore) DeleteRelayRouteRuleByID(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	rules, err := m.ListRelayRouteRules()
	if err != nil {
		return false, err
	}
	next := make([]model.RelayRouteRule, 0, len(rules))
	deleted := false
	for _, r := range rules {
		if r.ID == id {
			deleted = true
			continue
		}
		next = append(next, r)
	}
	if !deleted {
		return false, nil
	}
	if err := m.SetSetting(settingKeyGlobalRelayRoutes, next); err != nil {
		return false, err
	}
	return true, nil
}

// DeleteRelayRouteRule 按规则 ID 或节点对删除全局中继规则（保留兼容；若同时传 ID 与节点对，必须指向同一规则否则报错）。
func (m *MetaStore) DeleteRelayRouteRule(id, hostA, hostB string) (bool, error) {
	id = strings.TrimSpace(id)
	a, b := model.CanonicalHostPair(strings.TrimSpace(hostA), strings.TrimSpace(hostB))
	if id != "" && a != "" && b != "" && id != model.RelayRuleID(a, b) {
		return false, errors.New("conflicting relay rule selectors: id does not match host_a_id/host_b_id")
	}
	if id == "" && a != "" && b != "" {
		id = model.RelayRuleID(a, b)
	}
	return m.DeleteRelayRouteRuleByID(id)
}
