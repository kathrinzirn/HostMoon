// 中继路径规则类型、节点对规范化与展示格式化工具（无地图/ECharts 依赖）

export type TransferIPFamilyOption = 'auto' | 'ipv4' | 'ipv6';

export interface RelayRouteRuleItem {
  id: string;
  host_a_id: string;
  host_a_name?: string;
  host_a_iata?: string;
  host_b_id: string;
  host_b_name?: string;
  host_b_iata?: string;
  relay_host_id: string;
  relay_name?: string;
  relay_iata?: string;
  relay_online?: boolean;
  segment_a_family?: TransferIPFamilyOption;
  segment_b_family?: TransferIPFamilyOption;
  segment_a_effective_family?: 'ipv4' | 'ipv6' | '';
  segment_b_effective_family?: 'ipv4' | 'ipv6' | '';
  direct_ms?: number;
  relay_ms?: number;
  segment_a_ms?: number;
  segment_b_ms?: number;
  enabled: boolean;
  created_at?: string;
  updated_at?: string;
}

export interface RelayRouteEvaluation {
  host_a_id: string;
  host_b_id: string;
  relay_host_id: string;
  segment_a_effective_family?: 'ipv4' | 'ipv6' | '';
  segment_b_effective_family?: 'ipv4' | 'ipv6' | '';
  direct_ms?: number;
  relay_ms?: number;
  segment_a_ms?: number;
  segment_b_ms?: number;
}

export function normalizeTransferFamily(v?: string): TransferIPFamilyOption {
  if (v === 'ipv4' || v === 'ipv6') return v;
  return 'auto';
}

export function formatTransferFamily(v?: string): string {
  const f = normalizeTransferFamily(v);
  if (f === 'ipv4') return 'IPv4';
  if (f === 'ipv6') return 'IPv6';
  return 'Auto';
}

export function formatFamilyShort(v?: string): string {
  if (v === 'ipv4') return 'v4';
  if (v === 'ipv6') return 'v6';
  return '';
}

export function formatEffectiveSegmentFamily(policy?: string, effective?: string): string {
  const f = normalizeTransferFamily(policy);
  if (f === 'ipv4') return 'v4';
  if (f === 'ipv6') return 'v6';
  return formatFamilyShort(effective) || 'Auto';
}

export function canonicalPairKey(a: string, b: string): string {
  return a <= b ? `${a}|${b}` : `${b}|${a}`;
}

export function findRelayRuleForPair(
  rules: RelayRouteRuleItem[],
  hostAId: string,
  hostBId: string
): RelayRouteRuleItem | undefined {
  if (!hostAId || !hostBId || hostAId === hostBId) return undefined;
  const key = canonicalPairKey(hostAId, hostBId);
  return rules.find(
    (r) => r.enabled && Boolean(r.relay_host_id) && canonicalPairKey(r.host_a_id, r.host_b_id) === key
  );
}

export function getRuleSegmentPoliciesForPair(
  rule: RelayRouteRuleItem | undefined,
  sourceHostId: string,
  targetHostId: string
): { segA: TransferIPFamilyOption; segB: TransferIPFamilyOption } {
  return {
    segA: getRuleSegmentFamily(rule, sourceHostId),
    segB: getRuleSegmentFamily(rule, targetHostId),
  };
}

export function getRuleSegmentFamily(
  rule: RelayRouteRuleItem | undefined,
  endpointHostId: string
): TransferIPFamilyOption {
  if (!rule) return 'auto';
  if (endpointHostId === rule.host_a_id) return normalizeTransferFamily(rule.segment_a_family);
  if (endpointHostId === rule.host_b_id) return normalizeTransferFamily(rule.segment_b_family);
  return 'auto';
}

export function getRuleSegmentEffectiveFamily(
  rule: RelayRouteRuleItem | undefined,
  endpointHostId: string
): 'ipv4' | 'ipv6' | '' {
  if (!rule) return '';
  const raw =
    endpointHostId === rule.host_a_id
      ? rule.segment_a_effective_family
      : endpointHostId === rule.host_b_id
        ? rule.segment_b_effective_family
        : '';
  return raw === 'ipv4' || raw === 'ipv6' ? raw : '';
}

/** 构造所有「已被某条全局中继规则拆出并占用」的子段集合，禁止再叠加多级中继 */
export function buildLockedSubSegmentMap(rules: RelayRouteRuleItem[]): Map<string, RelayRouteRuleItem> {
  const m = new Map<string, RelayRouteRuleItem>();
  for (const r of rules) {
    if (!r.enabled || !r.relay_host_id) continue;
    m.set(canonicalPairKey(r.host_a_id, r.relay_host_id), r);
    m.set(canonicalPairKey(r.host_b_id, r.relay_host_id), r);
  }
  return m;
}
