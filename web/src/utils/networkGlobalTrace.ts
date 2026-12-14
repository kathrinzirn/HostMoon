export type GlobalTraceFamily = 'ipv4' | 'ipv6';

export interface GlobalTraceEndpoint {
  inbound?: string;
  egress?: string;
  egress_port?: number;
  egress_source?: 'control' | 'probe';
  use_public_egress?: boolean;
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
  lat?: number;
  lon?: number;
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
  public_egress_host_ids?: string[];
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

// 预览始终发送完整名单。即使没有节点也要保留 preview=1，区别于读取已保存配置。
export function globalTracePreviewQuery(saved: ReadonlySet<string>, draft: ReadonlySet<string>) {
  if (saved.size === draft.size && [...saved].every(id => draft.has(id))) return '';
  const query = new URLSearchParams({ preview: '1' });
  for (const id of [...draft].sort()) query.append('public_egress_host_id', id);
  return query.toString();
}

export function canChoosePublicEgress(node: GlobalTraceNode, saved: ReadonlySet<string>) {
  const { nat, private: privateAddress, mismatch, use_public_egress } = node.ipv4;
  return !!(nat || privateAddress || mismatch || use_public_egress || saved.has(node.id));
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

export interface GlobalTracePeer {
  key: string;
  node: GlobalTraceNode;
  candidate: GlobalTraceCandidate;
}

export function globalTracePeers(
  candidates: ReadonlyMap<string, GlobalTraceCandidate>,
  nodes: ReadonlyMap<string, GlobalTraceNode>,
  source: string,
  family: GlobalTraceFamily,
  search: string,
  preferredTarget?: string,
) {
  const peers: GlobalTracePeer[] = [];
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

function locationOf(node?: GlobalTraceNode | null) {
  const lat = node?.lat;
  const lon = node?.lon;
  if (typeof lat !== 'number' || typeof lon !== 'number' || !Number.isFinite(lat) || !Number.isFinite(lon) ||
      Math.abs(lat) > 90 || Math.abs(lon) > 180 || (lat === 0 && lon === 0)) return null;
  return { lat, lon, id: `${lat.toFixed(1)}/${lon.toFixed(1)}` };
}

// 同一地理位置只画一个地名，每条链路仍单独命中。缺坐标及与中心重合的对端保留在菜单中。
export function globalTraceLocations(source: GlobalTraceNode | null | undefined, peers: GlobalTracePeer[]) {
  const origin = locationOf(source);
  const groups = new Map<string, { id: string; lat: number; lon: number; peers: GlobalTracePeer[] }>();
  let missing = 0;
  // 菜单会随可用性和当前对端重排。同城弧线固定按主机 ID 分配位置。
  for (const peer of [...peers].sort((a, b) => a.node.id.localeCompare(b.node.id))) {
    const point = locationOf(peer.node);
    if (!point || point.id === origin?.id) {
      missing++;
      continue;
    }
    const group = groups.get(point.id);
    if (group) group.peers.push(peer);
    else groups.set(point.id, { ...point, peers: [peer] });
  }
  return { origin, groups: [...groups.values()], missing };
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
