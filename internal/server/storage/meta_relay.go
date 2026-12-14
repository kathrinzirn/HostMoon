package storage

import (
	"errors"
	"sort"
	"strings"

	"hostmoon/pkg/model"
)

const settingKeyGlobalRelayRoutes = "global_relay_routes"

// ListRelayRouteRules 返回所有已保存的全局路径中继规则。
func (m *MetaStore) ListRelayRouteRules() ([]model.RelayRouteRule, error) {
	if m == nil {
		return nil, nil
	}
	var rules []model.RelayRouteRule
	if err := m.GetSetting(settingKeyGlobalRelayRoutes, &rules); err != nil {
		if errors.Is(err, ErrNotFound) {
			return []model.RelayRouteRule{}, nil
		}
		return nil, err
	}
	if rules == nil {
		return []model.RelayRouteRule{}, nil
	}
	sort.Slice(rules, func(i, j int) bool {
		if rules[i].HostAID != rules[j].HostAID {
			return rules[i].HostAID < rules[j].HostAID
		}
		return rules[i].HostBID < rules[j].HostBID
	})
	return rules, nil
}

// FindRelayRouteRuleChecked 查找节点对 (hostA, hostB)（双向对称）是否存在已启用的全局中继规则，
// 并显式返回存储读取错误（供调度器与安全路径 fail-closed，严禁把读错误折叠成“无规则”，G5）。
func (m *MetaStore) FindRelayRouteRuleChecked(hostA, hostB string) (*model.RelayRouteRule, bool, error) {
	hostA = strings.TrimSpace(hostA)
	hostB = strings.TrimSpace(hostB)
	if m == nil || hostA == "" || hostB == "" || hostA == hostB {
		return nil, false, nil
	}
	a, b := model.CanonicalHostPair(hostA, hostB)
	rules, err := m.ListRelayRouteRules()
	if err != nil {
		return nil, false, err
	}
	for i := range rules {
		r := rules[i]
		if !r.Enabled {
			continue
		}
		ra, rb := model.CanonicalHostPair(r.HostAID, r.HostBID)
		if ra == a && rb == b && strings.TrimSpace(r.RelayHostID) != "" {
			cp := r
			return &cp, true, nil
		}
	}
	return nil, false, nil
}

// FindRelayRouteRule 查找节点对 (hostA, hostB)（双向对称）是否存在已启用的全局中继规则。
func (m *MetaStore) FindRelayRouteRule(hostA, hostB string) (*model.RelayRouteRule, bool) {
	rule, ok, err := m.FindRelayRouteRuleChecked(hostA, hostB)
	if err != nil {
		return nil, false
	}
	return rule, ok
}
