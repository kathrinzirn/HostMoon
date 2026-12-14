import type { TraceHopItem } from '../components/TraceRouteDrawer';
import type { GlobalTraceNode } from './networkGlobalTrace';

export type TraceDirectionStatus = 'reached' | 'partial' | 'timeout' | 'failed' | 'unavailable' | 'observed';

export interface TraceDirection {
  status: TraceDirectionStatus;
  hop_count: number;
  final_rtt_ms: number;
  hops?: TraceHopItem[];
  error?: string;
  target_addr?: string;
  target_port?: number;
  resolved_ip?: string;
}

export interface TraceRound {
  collected_at: string;
  forward: TraceDirection;
  reverse?: TraceDirection;
}

export interface RouteHistory {
  items: TraceRound[];
  source?: GlobalTraceNode;
  target?: GlobalTraceNode;
  can_configure?: boolean;
  can_run?: boolean;
  selected?: boolean;
  scheduled?: boolean;
  interval_hours?: number;
  reason?: string;
  warning?: string;
  last_error?: string;
  running?: boolean;
}

export const traceStatusText: Record<TraceDirectionStatus, string> = {
  reached: '终点有响应',
  partial: '仅中途响应',
  timeout: '全程无响应',
  failed: '采集失败',
  unavailable: '方向不可用',
  observed: '已采集',
};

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
  if (!out.length || !back.length) return { delta, path: '暂无足够的 AS 信息' };
  const i = out.findIndex((label, index) => label !== back[index]);
  if (i === -1 && out.length === back.length) return { delta, path: '已识别的 AS 序列一致' };
  const difference = i >= 0 && back[i] ? ` · ${out[i]} / ${back[i]}` : '';
  return { delta, path: `已识别的 AS 序列有差异${difference}` };
}
