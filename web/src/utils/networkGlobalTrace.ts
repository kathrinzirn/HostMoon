export type GlobalTraceFamily = 'ipv4' | 'ipv6';
export type GlobalTraceProtocol = 'tcp' | 'udp' | 'icmp';

export interface GlobalTraceEndpoint {
  protocols?: string[];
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
  protocol?: GlobalTraceProtocol;
  a_port?: number;
  b_port?: number;
}

export interface GlobalTraceCandidate extends GlobalTraceLink {
  from_a?: string[];
  from_b?: string[];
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

// 端口始终跟随主机。候选携带的能力与提示不属于配置，不能随链路一起提交。
export function canonicalGlobalTraceLink({ a, b, family, protocol, a_port, b_port }: GlobalTraceLink): GlobalTraceLink {
  const link: GlobalTraceLink = a < b ? { a, b, family } : { a: b, b: a, family };
  if (protocol !== undefined || a_port !== undefined || b_port !== undefined) {
    // 旧客户端省略全部选项表示保留原配置。编辑后恢复默认须显式写 TCP 和两个 0。
    link.protocol = protocol ?? 'tcp';
    link.a_port = (a < b ? a_port : b_port) ?? 0;
    link.b_port = (a < b ? b_port : a_port) ?? 0;
    // ICMP 保留有效端口供切回使用，禁用的非法输入不能阻断保存。
    if (link.protocol === 'icmp') {
      if (!validGlobalTracePort(link.a_port)) link.a_port = 0;
      if (!validGlobalTracePort(link.b_port)) link.b_port = 0;
    }
  }
  return link;
}

export function globalTraceOptionsChanged(link: GlobalTraceLink, saved?: GlobalTraceLink) {
  return (link.protocol ?? 'tcp') !== (saved?.protocol ?? 'tcp') ||
    (link.a_port ?? 0) !== (saved?.a_port ?? 0) || (link.b_port ?? 0) !== (saved?.b_port ?? 0);
}

export function validGlobalTracePort(port?: number) {
  return port === undefined || (Number.isInteger(port) && port >= 0 && port <= 65535);
}

const mappedInbound = /^(?:\[([^\]]+)\]|([^:]+)):(\d+)$/;

export function globalTraceInboundAddress(inbound?: string) {
  const parts = inbound?.match(mappedInbound);
  return parts?.[1] ?? parts?.[2] ?? inbound;
}

export function globalTraceDefaultPort(endpoint?: GlobalTraceEndpoint) {
  const port = endpoint?.egress_port || Number(endpoint?.inbound?.match(mappedInbound)?.[3]);
  return port && validGlobalTracePort(port) ? port : undefined;
}

export function globalTraceTargetPort(link: GlobalTraceLink, target: GlobalTraceNode) {
  if (link.protocol === 'icmp' || (target.id !== link.a && target.id !== link.b)) return undefined;
  const port = target.id === link.a ? link.a_port : link.b_port;
  return validGlobalTracePort(port) ? port || globalTraceDefaultPort(target[link.family]) : undefined;
}

// 新服务返回每个方向在拓扑、目标与探测源约束下的可用协议。旧服务只计算 TCP。
export function globalTraceProtocolAvailable(candidate: GlobalTraceCandidate, protocol: GlobalTraceProtocol) {
  if (!candidate.from_a && !candidate.from_b) return !candidate.reason && protocol === 'tcp';
  return !!(candidate.from_a?.includes(protocol) || candidate.from_b?.includes(protocol));
}

export function globalTraceCandidateForProtocol(
  candidate: GlobalTraceCandidate,
  nodes: ReadonlyMap<string, GlobalTraceNode>,
  protocol: GlobalTraceProtocol = 'tcp',
): GlobalTraceCandidate {
  const { a, b, family, reason, warning } = candidate;
  const nodeA = nodes.get(a);
  const nodeB = nodes.get(b);
  const fromA = candidate.from_a ?? nodeA?.[family]?.protocols;
  const fromB = candidate.from_b ?? nodeB?.[family]?.protocols;
  if ((reason && (protocol === 'tcp' || !candidate.from_a || !candidate.from_b)) ||
      (!fromA && !fromB && protocol === 'tcp')) return candidate;
  const next = {
    ...candidate,
    from_a: fromA ?? ['tcp'],
    from_b: fromB ?? ['tcp'],
  };
  // 旧字段说明 TCP。新协议的可用方向由服务端按该协议分别计算。
  if (protocol !== 'tcp' && candidate.from_a && candidate.from_b) next.reason = undefined;
  const forward = next.from_a.includes(protocol);
  const reverse = next.from_b.includes(protocol);
  if (!forward && !reverse) {
    next.reason = `当前链路不支持 ${protocol.toUpperCase()}`;
    next.warning = undefined;
  } else if (forward !== reverse) {
    const nameA = nodeA?.name || a;
    const nameB = nodeB?.name || b;
    next.warning = protocol === 'tcp' && warning ? warning : `仅 ${forward ? nameA : nameB} → ${forward ? nameB : nameA}`;
  } else if (candidate.from_a && candidate.from_b) {
    next.warning = undefined;
  }
  return next;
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

// 保留其他中心和协议栈的选择。重复勾选、批选不能覆盖已有的探测设置。
export function updateGlobalTraceSelection(
  selected: ReadonlyMap<string, GlobalTraceLink>,
  changes: GlobalTraceCandidate[],
  checked: boolean,
): Map<string, GlobalTraceLink> {
  const next = new Map(selected);
  for (const change of changes) {
    const { a, b } = change;
    const key = globalTraceKey(change);
    if (!checked) next.delete(key);
    else if (!change.reason && a && b && a !== b && !next.has(key)) {
      next.set(key, canonicalGlobalTraceLink(change));
    }
  }
  return next;
}

// 临时取消勾选、批选或在地球上重新选线，都只改变选择集，不清空对应编辑值。
export function selectedGlobalTraceLinks(
  selection: ReadonlyMap<string, GlobalTraceLink>,
  options: ReadonlyMap<string, GlobalTraceLink>,
) {
  return new Map([...selection].map(([key, link]) => [key, options.get(key) ?? link]));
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
  for (const [key, link] of selected) {
    const candidate = candidates.get(key);
    if (!candidate || candidate.reason) continue;
    const protocol = link.protocol ?? 'tcp';
    if (candidate.from_a && candidate.from_b) {
      count += Number(candidate.from_a.includes(protocol)) + Number(candidate.from_b.includes(protocol));
    } else if (protocol === 'tcp') {
      count += candidate.warning ? 1 : 2;
    }
  }
  return count;
}
