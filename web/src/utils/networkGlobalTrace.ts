export type GlobalTraceFamily = 'ipv4' | 'ipv6';

export interface GlobalTraceEndpoint {
  inbound?: string;
  egress?: string;
  nat?: boolean;
  mismatch?: boolean;
  private?: boolean;
  native_ipv6?: boolean;
  reason?: string;
}

export interface GlobalTraceNode {
  id: string;
  name: string;
  iata?: string;
  online: boolean;
  ipv4: GlobalTraceEndpoint;
  ipv6: GlobalTraceEndpoint;
}

export interface GlobalTraceLink {
  a: string;
  b: string;
  family: GlobalTraceFamily;
}

export interface GlobalTraceCandidate extends GlobalTraceLink {
  reason?: string;
  warning?: string;
}

export interface GlobalTraceConfig {
  revision: number;
  enabled: boolean;
  interval_hours: number;
  links: GlobalTraceLink[];
  updated_at?: string;
}

export interface GlobalTraceSnapshot {
  config: GlobalTraceConfig;
  nodes: GlobalTraceNode[];
  candidates: GlobalTraceCandidate[];
}

export function globalTraceKey({ a, b, family }: GlobalTraceLink): string {
  return JSON.stringify(a < b ? [family, a, b] : [family, b, a]);
}

// 保留其他中心和协议栈的选择。只提交链路标识，不把候选的提示和禁用原因写入配置。
export function updateGlobalTraceSelection(
  selected: ReadonlyMap<string, GlobalTraceLink>,
  changes: GlobalTraceCandidate[],
  checked: boolean,
): Map<string, GlobalTraceLink> {
  const next = new Map(selected);
  for (const change of changes) {
    const { a, b, family } = change;
    const key = globalTraceKey(change);
    if (!checked) next.delete(key);
    else if (!change.reason && a && b && a !== b) {
      next.set(key, a < b ? { a, b, family } : { a: b, b: a, family });
    }
  }
  return next;
}

export function globalTracePeers(
  candidates: ReadonlyMap<string, GlobalTraceCandidate>,
  nodes: ReadonlyMap<string, GlobalTraceNode>,
  source: string,
  family: GlobalTraceFamily,
  search: string,
  preferredTarget?: string,
) {
  const peers = [];
  const query = search.trim().toLowerCase();
  for (const [key, candidate] of candidates) {
    const { a, b } = candidate;
    if (candidate.family !== family || a === b || (a !== source && b !== source)) continue;
    const node = nodes.get(a === source ? b : a);
    if (!node) continue;
    const endpoint = node[family];
    if (query && ![node.name, node.iata, node.id, endpoint?.inbound, endpoint?.egress]
      .some((value) => value?.toLowerCase().includes(query))) continue;
    peers.push({ key, candidate, node });
  }
  return peers.sort((x, y) =>
    Number(y.node.id === preferredTarget) - Number(x.node.id === preferredTarget) ||
    Number(!!x.candidate.reason) - Number(!!y.candidate.reason) ||
    (x.node.name || x.node.id).localeCompare(y.node.name || y.node.id, 'zh-CN'),
  );
}

// 预览按可测方向计数，保留的失效选择不再占用任务数。
export function globalTraceTaskCount(
  selected: ReadonlyMap<string, GlobalTraceLink>,
  candidates: ReadonlyMap<string, GlobalTraceCandidate>,
) {
  let count = 0;
  for (const key of selected.keys()) {
    const candidate = candidates.get(key);
    if (candidate && !candidate.reason) count += candidate.warning ? 1 : 2;
  }
  return count;
}
