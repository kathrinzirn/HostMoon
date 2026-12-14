import type { ChinaReturnWaypoint } from '../components/ChinaReturnGlobe';
import type { GlobalTraceFamily, GlobalTraceNode, GlobalTraceProtocol } from './networkGlobalTrace';

export interface TraceHopItem {
  ttl: number;
  ip?: string;
  hostname?: string;
  asn?: string;
  org?: string;
  isp?: string;
  location?: string;
  geo_overridden?: boolean;
  geo_override_iata?: string;
  orig_location?: string;
  rtt_ms: number;
  min_rtt_ms: number;
  max_rtt_ms: number;
  loss_pct: number;
  timeout: boolean;
  tag?: string;
}

export interface NetTraceRecordItem {
  id: number;
  source_host_id: string;
  source_host_name?: string;
  target_id?: string;
  target_name: string;
  target_addr: string;
  target_port?: number;
  resolved_ip?: string;
  iata: string;
  isp: string;
  family: string;
  protocol: string;
  route_label: string;
  route_path?: string;
  route_detail: string;
  route_tier: 'premium' | 'direct' | 'transit' | 'normal' | string;
  asn_path: string[];
  route_signature: string;
  changed_from?: string;
  hop_count: number;
  final_rtt_ms: number;
  success: boolean;
  error?: string;
  hops?: TraceHopItem[];
  waypoints?: ChinaReturnWaypoint[];
  collected_at: string;
}

export interface ChinaTraceTarget {
  sourceHostId: string;
  sourceHostName: string;
  iata: string;
  cityLabel: string;
  isp: string;
  family: 'ipv4' | 'ipv6';
  lineKey: string;
  protocol: string;
}

// 切换历史地址族时使用当前观测源和实际目标的目录，不依赖延迟样本。固定线路也必须匹配原源。
export function chinaTraceFamilies(choices: ReadonlyMap<string, ChinaTraceTarget>, current: ChinaTraceTarget) {
  const keys = new Map<GlobalTraceFamily, string>();
  for (const row of choices.values()) {
    if (row.sourceHostId === current.sourceHostId && row.iata === current.iata &&
        row.isp === current.isp && row.protocol === current.protocol) {
      keys.set(row.family, row.lineKey);
    }
  }
  keys.set(current.family, current.lineKey);
  return keys;
}

export interface TraceLink {
  sourceHostId: string;
  targetHostId: string;
  family: GlobalTraceFamily;
}

export interface TraceCursor extends TraceLink {
  selectedAt: string;
  roundKey?: string;
  month?: string;
  direction: 'forward' | 'reverse';
}

// 对调端点继续比较同一轮。这里只记时间和方向，跳点始终从当前授权的响应读取。
export function recallTraceCursor(link: TraceLink, cursor?: TraceCursor | null) {
  if (!cursor || cursor.family !== link.family) return;
  if (cursor.sourceHostId === link.sourceHostId && cursor.targetHostId === link.targetHostId) return cursor;
  if (cursor.sourceHostId === link.targetHostId && cursor.targetHostId === link.sourceHostId) {
    return { selectedAt: cursor.selectedAt, ...(cursor.roundKey && { roundKey: cursor.roundKey }),
      ...(cursor.month && { month: cursor.month }), direction: 'forward' as const };
  }
}

interface ObservedLine {
  target_host_id?: string;
  route_mode?: string;
  relay_host_id?: string;
  family?: string;
}

// 保留当前观测方向。反向配置的直连目标、已停用地址族的历史均由服务端按主机对查询。
export function traceLinkForTarget(sourceHostId: string, line?: ObservedLine | null, selection?: TraceLink | null): TraceLink | null {
  const targetHostId = line?.target_host_id;
  if (!sourceHostId || !targetHostId || sourceHostId === targetHostId ||
      (line.route_mode && line.route_mode !== 'direct') || line.relay_host_id) return null;
  if (selection?.sourceHostId === sourceHostId && selection.targetHostId === targetHostId) return selection;
  return { sourceHostId, targetHostId, family: line.family === 'ipv6' ? 'ipv6' : 'ipv4' };
}

export type TraceDirectionStatus = 'reached' | 'partial' | 'timeout' | 'failed' | 'unavailable' | 'observed';

// 路由历史只依赖两种视图共有的测量字段。最小/最大 RTT 不会出现在游客的跳点中。
export type TraceHistoryHop = Omit<TraceHopItem, 'min_rtt_ms' | 'max_rtt_ms'> & {
  min_rtt_ms?: number;
  max_rtt_ms?: number;
};

export interface TraceDirection {
  protocol?: GlobalTraceProtocol;
  status: TraceDirectionStatus;
  hop_count: number;
  final_rtt_ms: number;
  hops?: TraceHistoryHop[];
  error?: string;
  target_addr?: string;
  target_port?: number;
  resolved_ip?: string;
  used_public_egress?: boolean;
}

export interface TraceRound {
  history_id?: number;
  china?: NetTraceRecordItem;
  collected_at: string;
  forward: TraceDirection;
  reverse?: TraceDirection;
}

export interface RouteHistory {
  protocol?: GlobalTraceProtocol;
  source_port?: number;
  target_port?: number;
  items: TraceRound[];
  next_cursor?: string;
  history_revision?: string;
  source?: GlobalTraceNode;
  target?: GlobalTraceNode;
  can_configure?: boolean;
  can_edit_geo?: boolean;
  can_run?: boolean;
  selected?: boolean;
  scheduled?: boolean;
  interval_hours?: number;
  reason?: string;
  warning?: string;
  last_error?: string;
  running?: boolean;
}

export function traceProtocolLabel(value?: GlobalTraceProtocol) {
  return value === 'icmp' ? 'ICMP' : value === 'udp' ? 'UDP' : 'TCP';
}

// UI 里的左右顺序与本轮观测源一致。历史使用记录自身的协议和实测目标，不能套用当前配置。
export function traceEndpointLabel(addr: string, port?: number, protocol?: GlobalTraceProtocol) {
  if (!addr) return '';
  if (protocol === 'icmp' || !port) return addr;
  return `${addr.includes(':') ? `[${addr}]` : addr}:${port}`;
}

export const traceStatusText: Record<TraceDirectionStatus, string> = {
  reached: '终点有响应',
  partial: '仅中途响应',
  timeout: '全程超时',
  failed: '采集失败',
  unavailable: '方向不可用',
  observed: '已采集',
};

// 历史只按本轮的实际目标解释。当前出口设置可能已变更，游客也只需要方向和响应语义。
export function traceEgressNotice(round: TraceRound | undefined, family: GlobalTraceFamily) {
  if (family !== 'ipv4' || !round) return '';
  const directions = [
    { name: '去程', data: round.forward },
    { name: '回程', data: round.reverse },
  ].filter(d => d.data?.used_public_egress);
  if (!directions.length) return '';
  const names = directions.map(d => d.name).join('和');
  const result = directions.every(d => d.data?.status === 'reached') ? '响应来自公网出口' : '目标为公网出口';
  return `${names}${result}，内网主机可达性未知。`;
}

// 同一 TTL 的多个 ASN 属于并列响应，不应串成连续跳点或按响应先后判为路径不同。
export function observedASPath(direction: TraceDirection) {
  const groups = new Map<number, Set<string>>();
  for (const hop of direction.hops || []) {
    if (hop.timeout || !hop.asn || !/^\d+$/.test(hop.asn)) continue;
    if (!groups.has(hop.ttl)) groups.set(hop.ttl, new Set());
    groups.get(hop.ttl)!.add(hop.asn);
  }
  const path: string[] = [];
  for (const [, asns] of [...groups].sort(([a], [b]) => a - b)) {
    const label = [...asns].sort().map(asn => `AS${asn}`).join('/');
    if (path.at(-1) !== label) path.push(label);
  }
  return path;
}

// 只比较同轮、终点有响应的可见 AS 序列。空跳、私网段和缺失的 ASN 都不能证明路径对称。
export function compareTraceRound(round: TraceRound) {
  const { forward, reverse } = round;
  if (!reverse || forward.status !== 'reached' || reverse.status !== 'reached') return null;
  const out = observedASPath(forward);
  const back = observedASPath(reverse).reverse();
  const delta = forward.final_rtt_ms > 0 && reverse.final_rtt_ms > 0
    ? reverse.final_rtt_ms - forward.final_rtt_ms : null;
  if (!out.length || !back.length) return { delta, path: 'AS 信息不足' };
  const i = out.findIndex((label, index) => label !== back[index]);
  if (i === -1 && out.length === back.length) return { delta, path: '可见 AS 序列一致' };
  const difference = i >= 0 && back[i] ? ` · ${out[i]} / ${back[i]}` : '';
  return { delta, path: `可见 AS 序列不同${difference}` };
}
