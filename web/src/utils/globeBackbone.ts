import { hasGlobeCoordinates } from './continents.ts';
import { clampLat, computeInitialGlobeCamera, DEFAULT_GLOBAL_GLOBE_ZOOM, type GlobeCamera, type GlobeRegionKey } from './globeMath.ts';

type Location = { lat: number; lon: number };

// 全网和单源共用同一个复位点。大区选择优先，缺少坐标时才按可见节点取景。
export function networkGlobeCamera(
  region: GlobeRegionKey, source: Location | undefined, nodes: readonly Location[], fitOverview: boolean,
): GlobeCamera {
  if (region !== 'GLOBAL') return computeInitialGlobeCamera(region);
  const zoom = fitOverview ? 1 : DEFAULT_GLOBAL_GLOBE_ZOOM;
  if (source && hasGlobeCoordinates(source)) {
    return { lon: source.lon, lat: clampLat(source.lat), zoom };
  }
  return { ...computeInitialGlobeCamera(region, undefined, nodes.filter(hasGlobeCoordinates)), zoom };
}

export type GlobeMetricLabel = 'P50' | 'P95' | 'MAX';

export interface BackboneNodeMetricLike {
  id: string;
  name: string;
  iata?: string;
  region?: string;
  lat: number;
  lon: number;
  peer_count: number;
  avg_p50_ms?: number;
  avg_p95_ms?: number;
  avg_max_ms?: number;
  v4_p50_ms?: number;
  v4_p95_ms?: number;
  v4_max_ms?: number;
  v6_p50_ms?: number;
  v6_p95_ms?: number;
  v6_max_ms?: number;
  avg_loss_pct: number;
}

export interface RepresentativeNodeSummary<T extends BackboneNodeMetricLike = BackboneNodeMetricLike> {
  iata: string;
  label: string;
  nodeCount: number;
  peerCount: number;
  bestNode: T;
  bestMs: number;
  v4Ms: number;
  v6Ms: number;
  lossPct: number;
  nodes: T[];
}

export function pickBackboneMetricMs(
  node: BackboneNodeMetricLike,
  metricLabel: GlobeMetricLabel,
  stack: 'all' | 'v4' | 'v6' = 'all'
): number {
  if (stack === 'v4') {
    if (metricLabel === 'P95') return Number(node.v4_p95_ms || node.v4_p50_ms || 0);
    if (metricLabel === 'MAX') return Number(node.v4_max_ms || node.v4_p95_ms || node.v4_p50_ms || 0);
    return Number(node.v4_p50_ms || node.v4_p95_ms || 0);
  }
  if (stack === 'v6') {
    if (metricLabel === 'P95') return Number(node.v6_p95_ms || node.v6_p50_ms || 0);
    if (metricLabel === 'MAX') return Number(node.v6_max_ms || node.v6_p95_ms || node.v6_p50_ms || 0);
    return Number(node.v6_p50_ms || node.v6_p95_ms || 0);
  }
  if (metricLabel === 'P95') return Number(node.avg_p95_ms || node.avg_p50_ms || 0);
  if (metricLabel === 'MAX') return Number(node.avg_max_ms || node.avg_p95_ms || node.avg_p50_ms || 0);
  return Number(node.avg_p50_ms || node.avg_p95_ms || 0);
}

/**
 * 在给定 IATA 城市的所有骨干节点中，挑选全球 Peer 平均延迟最好（最低且有效）的代表节点。
 * - 优先比较有效延迟 (> 0) 的低值；
 * - 延迟接近 (< 0.05ms) 时优先丢包更低、Peer 数更多、名称字典序靠前者。
 */
export function pickRepresentativeBackboneNode<T extends BackboneNodeMetricLike>(
  nodes: T[],
  iata: string | undefined,
  metricLabel: GlobeMetricLabel
): RepresentativeNodeSummary<T> | null {
  if (!Array.isArray(nodes) || nodes.length === 0) return null;
  const code = String(iata || '').trim().toUpperCase();
  const candidates = code
    ? nodes.filter((n) => String(n.iata || '').trim().toUpperCase() === code)
    : nodes;
  if (candidates.length === 0) return null;

  const sorted = candidates.slice().sort((a, b) => {
    const ma = pickBackboneMetricMs(a, metricLabel, 'all');
    const mb = pickBackboneMetricMs(b, metricLabel, 'all');
    const va = Number.isFinite(ma) && ma > 0 ? ma : Number.POSITIVE_INFINITY;
    const vb = Number.isFinite(mb) && mb > 0 ? mb : Number.POSITIVE_INFINITY;
    if (va !== vb && Math.abs(va - vb) > 0.05) return va - vb;
    const la = Number.isFinite(a.avg_loss_pct) ? a.avg_loss_pct : 100;
    const lb = Number.isFinite(b.avg_loss_pct) ? b.avg_loss_pct : 100;
    if (Math.abs(la - lb) > 0.05) return la - lb;
    if ((b.peer_count || 0) !== (a.peer_count || 0)) return (b.peer_count || 0) - (a.peer_count || 0);
    return a.name.localeCompare(b.name);
  });

  const best = sorted[0];
  const resolvedIata = code || String(best.iata || '').trim().toUpperCase();
  const bestMs = pickBackboneMetricMs(best, metricLabel, 'all');
  const v4Ms = pickBackboneMetricMs(best, metricLabel, 'v4');
  const v6Ms = pickBackboneMetricMs(best, metricLabel, 'v6');
  const peerCount = Math.max(0, ...sorted.map((n) => Number(n.peer_count || 0)));

  return {
    iata: resolvedIata,
    label: resolvedIata || best.name,
    nodeCount: sorted.length,
    peerCount: Number(best.peer_count || 0) || peerCount,
    bestNode: best,
    bestMs: Number.isFinite(bestMs) && bestMs > 0 ? bestMs : 0,
    v4Ms: Number.isFinite(v4Ms) && v4Ms > 0 ? v4Ms : 0,
    v6Ms: Number.isFinite(v6Ms) && v6Ms > 0 ? v6Ms : 0,
    lossPct: Number.isFinite(best.avg_loss_pct) ? best.avg_loss_pct : 0,
    nodes: sorted,
  };
}

export interface StackBadgeMetric {
  text: string;
  color: string;
}

/** 构造与 P3 一致的统一 v4 / v6 紧凑指标片段（单节点、多节点、单栈、双栈格式完全一致） */
export function buildUnifiedStackMetricHtml(
  v4: StackBadgeMetric | null,
  v6: StackBadgeMetric | null,
  fallback: StackBadgeMetric | null,
  tagBg: string,
  tagFg: string
): string {
  const pill = (tag: 'v4' | 'v6', m: StackBadgeMetric) =>
    `<span style="display:inline-flex;align-items:center;gap:2.5px"><span style="font-size:9px;padding:0 3.5px;border-radius:4px;background:${tagBg};color:${tagFg};font-weight:600;line-height:14px">${tag}</span><b style="color:${m.color}">${m.text}</b></span>`;

  const parts: string[] = [];
  if (v4) parts.push(pill('v4', v4));
  if (v6) parts.push(pill('v6', v6));

  if (parts.length > 0) {
    return `<span style="display:inline-flex;align-items:center;gap:6px;flex-shrink:0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-variant-numeric:tabular-nums">${parts.join('')}</span>`;
  }
  const fb = fallback ?? { text: '—', color: '#94a3b8' };
  return `<span style="display:inline-flex;align-items:center;flex-shrink:0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-variant-numeric:tabular-nums"><b style="color:${fb.color}">${fb.text}</b></span>`;
}
