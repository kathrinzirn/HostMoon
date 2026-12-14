import { useGlobeWindow } from './GlobeMainWindow';
import { useOverlayStackEntry } from './ui/Sheet';
import { GlobeViewContext } from './GlobalGlobeStage';
import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { ArrowUpRight, Check, Grid3X3, Maximize2, X } from 'lucide-react';
import { GlassButton, useIsDarkTheme } from '@/components/ui/GlassPrimitives';
import { ChartFullscreenModal } from './ChartFullscreenModal';
import {
  Globe3DCanvas,
  type GlobeArcFlow,
  type GlobeArcItem,
  type GlobeCameraLock,
  type GlobeNodeItem,
  type GlobeSelectAnchorRect,
  type GlobeSelectScreenPos,
} from './Globe3DCanvas';
import { useCoarsePointer, useIsMobile } from '../hooks/useMediaQuery';
import {
  escapeHtml,
  fmtBps,
  fmtBytes,
  fmtLatency,
  fmtRelativeTime,
  fmtUptime,
  healthColor,
  latencyColor,
} from '../api';
import {
  CAMERA_LOCK_DEFAULT_ZOOM_COMPACT,
  CAMERA_LOCK_DEFAULT_ZOOM_DESKTOP,
  type LinkHealthInfo,
  type LinkHealthState,
  type LinkLiveStats,
  buildGlobeArcFlow,
  compareHealthState,
  effectiveAlertState,
  formatDurationSince,
  healthStateColor,
  healthStateMeta,
  isAlertState,
  isCriticalOrOutage,
  isSevereState,
  normalizeHealthState,
  pickWorstHealthState,
  useNowTick,
} from '../utils/linkHealth';
import {
  buildUnifiedStackMetricHtml,
  pickBackboneMetricMs,
  pickRepresentativeBackboneNode,
  type StackBadgeMetric,
} from '../utils/globeBackbone';
import {
  clampLat,
  computeInitialGlobeCamera,
  estimateNodeAvoidRect,
  greatCircleAngle,
  normalizeLon,
  placeAnchoredPopoverBox,
  planGlobeShowcaseRoute,
  type GlobeAvoidRect,
  type GlobeCamera,
  type GlobeFloatSide,
  type GlobeRegionKey,
} from '../utils/globeMath';
import { getGlobeFocusRegions, GLOBE_REGION_META_MAP, hasGlobeCoordinates, isGlobeContinentRegion } from '../utils/continents';
import { dedupePhysicalGeoTargets, findMeasuredPeer } from '../utils/globeDedupe';

export interface GeoNodePoint {
  id: string;
  targetId?: string;
  targetHostId?: string;
  name: string;
  iata?: string;
  region?: string;
  protocol?: string;
  family?: string;
  lat: number;
  lon: number;
  p50Ms?: number;
  p95Ms: number;
  meanMs?: number;
  maxMs?: number;
  metricMs?: number;
  lossPct: number;
  routeMode?: string;
  relayHostId?: string;
  status?: string;
  /** 最近 3 分钟实时探测统计（可选） */
  live?: LinkLiveStats;
  /** 链路健康诊断态（可选） */
  health?: LinkHealthInfo;
  /** 同地区包含多个独立目标节点时的去重子节点列表（用于角标计数与悬停摘要展示） */
  clusterTargets?: GeoNodePoint[];
  /** 当前显示的城市簇包含四网观测点，骨干巡展时也要显示该城市。 */
  hasChinaISP?: boolean;
  /** 管理端当前源与此主机对实际留存的路由地址族。 */
  traceFamilies?: readonly ('ipv4' | 'ipv6')[];
}

export interface BackboneNodeData {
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
  live?: LinkLiveStats;
  health?: LinkHealthInfo;
  worst_state?: LinkHealthState;
  alert_count?: number;
  suppressed?: boolean;
}

export interface BackboneEdgeData {
  from_id: string;
  to_id: string;
  p50_ms: number;
  p95_ms: number;
  max_ms: number;
  loss_pct: number;
  /** 后端 BackboneEdgeDTO 扁平实时健康字段（algo_spec.md §4.1） */
  live_p50_ms?: number;
  live_loss_pct?: number;
  live_jitter_ms?: number;
  state?: LinkHealthState;
  /** 真实物理链路流态（不受范围开关或常态高丢包/长期不可达抑制） */
  flow_state?: LinkHealthState;
  /** 为 true 时保留物理流态动效，严禁渲染红色/异常告警视觉 */
  suppressed?: boolean;
  expected_rtt_ms?: number;
  stretch?: number;
  /** 可选嵌套实时/健康对象 */
  live?: LinkLiveStats;
  health?: LinkHealthInfo;
}

export interface BackboneTopologyData {
  nodes: BackboneNodeData[];
  edges: BackboneEdgeData[];
}

export interface SourcePickerOption {
  region?: string;
  countryCode?: string;
  id: string;
  name: string;
  iata?: string;
  lat?: number;
  lon?: number;
  worst_state?: LinkHealthState;
  alert_count?: number;
  /** 是否支持快捷跳转至中国四网视图（独立于主机遥测是否公开） */
  hasChinaNet?: boolean;
}

export interface WorldGeoSourcePickerConfig {
  availableSources: SourcePickerOption[];
  activeSourceId?: string;
  onSelectSource: (sourceId: string) => void;
}

export interface GlobeFocusedCluster {
  iata: string;
  label: string;
  nodeCount: number;
  peerCount: number;
  bestNode: BackboneNodeData;
  bestMs: number;
  v4Ms: number;
  v6Ms: number;
  lossPct: number;
  nodes: BackboneNodeData[];
}

export interface GeoHostBillingSummary {
  billedBytes: number;
  quotaBytes: number;
  quotaUsedPct: number;
  billedP95Mbps: number;
}

/** 融合在 3D 地球节点卡片/浮窗中的脱敏主机运行态指标（绝不含真实 IP / hostname / 内部 host_id / vendor） */
export interface GeoHostTelemetry {
  id: string;
  alias: string;
  iata?: string;
  region?: string;
  lat?: number;
  lon?: number;
  online: boolean;
  stale?: boolean;
  lastSeenMs?: number;
  healthScore?: number;
  cpuPct?: number;
  memPct?: number;
  rxBps?: number;
  txBps?: number;
  uptimeSec?: number;
  billing?: GeoHostBillingSummary | null;
  hasChinaNet?: boolean;
}

/** 小地图点击节点后，通知主大地球同步飞行定位并弹出该城市详情浮窗 */
export interface ExternalCityFocusRequest {
  nonce: number;
  iata?: string;
  label?: string;
  lat: number;
  lon: number;
  nodeId?: string;
}

export interface WorldGeoMapProps {
  source?: { id?: string; name: string; iata?: string; lat: number; lon: number };
  targets: GeoNodePoint[];
  /** 全网无源骨干 Mesh 拓扑数据（自动旋转预览态展示全网互联与每节点到其他 peer 平均延迟） */
  backbone?: BackboneTopologyData | null;
  focusRegion?: GlobeRegionKey;
  regionFocusRequest?: number;
  /** 显式选择拓扑时，播放、暂停和大区定位只影响镜头。 */
  topology?: 'backbone' | 'source';
  metricLabel?: 'P50' | 'P95' | 'MAX';
  height?: number | string;
  /** 是否开启拖拽/缩放旋转（主地图默认开启；紧凑预览按调用方设置） */
  interactive?: boolean;
  /** 是否在右上角展示全屏放大按钮（触屏与桌面主大地图默认开启；小地图默认关闭保持简洁，可显式传 false 禁用） */
  allowFullscreen?: boolean;
  /** 全屏弹窗标题 */
  fullscreenTitle?: React.ReactNode;
  selectedTargetId?: string;
  /** 用户选择的观测目标；悬停高亮独立于镜头。 */
  routeTargetId?: string;
  onSelectTarget?: (target: GeoNodePoint) => void;
  onSelectTrace?: (target: GeoNodePoint) => void;
  onInspectSource?: () => void;
  detailPanelOpen?: boolean;
  targetSourceId?: string;
  /** 启用点击地球城市节点展开可交互节点浮窗并切换观测源（替代直接选中目标） */
  sourcePicker?: WorldGeoSourcePickerConfig;
  /** 实时回调当前展示的城市簇及该 IATA 下全球延迟最优的代表节点（随巡展/悬停/点击实时切换） */
  onFocusedClusterChange?: (cluster: GlobeFocusedCluster | null) => void;
  /** 是否开启自动缓慢自转与地区节点轮番优雅展开（大地球默认开启，用户手动操作后立即切回标准源→目标视图） */
  autoTour?: boolean;
  /** 通知外层当前是否处于无源「全球骨干」动态预览态 */
  onPreviewModeChange?: (isBackbonePreview: boolean) => void;
  /** 手动切源锁定序号：非 0 且变化时退出骨干巡展、切为标准 SRC → 目标视图并锁定在当前 source 地区中心，直到点击「自转」解除 */
  lockSourceNonce?: number;
  /** 用户点击右上角「自转」按钮解除源视角锁定时回调 */
  onUnlockSource?: () => void;
  /** 拓扑数据是否正在加载中 */
  loading?: boolean;
  /** 自定义加载提示文案 */
  loadingLabel?: string;
  /** 是否强制以紧凑小地球模式渲染（配合 aspect-ratio + height="100%" 响应式特写卡片） */
  compact?: boolean;
  fitOverview?: boolean;
  viewportInsetRight?: number;
  viewportInsetTop?: number;
  controlsTopOffset?: number;
  boundRegion?: boolean;
  /** 可选脱敏主机指标列表：传入后在自动巡航卡、悬停卡、当前观测源卡与点击浮窗中优雅融合 CPU/RAM/流量/在线时长 */
  hostTelemetry?: ReadonlyArray<GeoHostTelemetry>;
  /** 点击节点浮窗中「四网」快捷入口时回调 */
  onOpenChinaNet?: (hostId: string) => void;
  /** 管理端点击节点浮窗中「详情」快捷入口时回调 */
  onOpenHostDetail?: (hostId: string) => void;
  /** 显式隐藏所有网络状态告警视觉（圆点、红环、告警总结条），保留延迟与丢包基础数值 */
  suppressAlerts?: boolean;
  /** 小地图点击节点时回调外层以联动主大地球定位并展开浮窗（不再在小地图内部弹大浮窗） */
  onMiniNodeClick?: (req: Omit<ExternalCityFocusRequest, 'nonce'>) => void;
  /** 外部请求主大地球平滑飞向指定城市并自动弹出对应 P4 节点详情浮窗 */
  externalFocusCity?: ExternalCityFocusRequest | null;
  /** 左下角巡航徽章文案（默认「全球骨干」） */
  previewBadgeLabel?: string;
}

interface HostTelemetryIndex {
  list: ReadonlyArray<GeoHostTelemetry>;
  byId: Map<string, GeoHostTelemetry>;
  byName: Map<string, GeoHostTelemetry>;
}

function buildHostTelemetryIndex(list?: ReadonlyArray<GeoHostTelemetry>): HostTelemetryIndex | null {
  if (!list || list.length === 0) return null;
  const byId = new Map<string, GeoHostTelemetry>();
  const byName = new Map<string, GeoHostTelemetry>();
  for (const item of list) {
    if (item.id) byId.set(item.id, item);
    const key = String(item.alias || '').trim().toLowerCase();
    if (key && !byName.has(key)) byName.set(key, item);
  }
  return { list, byId, byName };
}

function lookupHostTelemetry(
  idx: HostTelemetryIndex | null | undefined,
  rawId?: string,
  rawName?: string
): GeoHostTelemetry | null {
  if (!idx) return null;
  const cleanId = String(rawId || '').replace(/^(peer|src):/, '').trim();
  if (cleanId) {
    const hit = idx.byId.get(cleanId);
    if (hit) return hit;
    // 公开标识有确定的主体，不能把同名主机的遥测或操作关联到它。
    if (cleanId.startsWith('pub_') || cleanId.startsWith('ptgt_')) return null;
  }
  const cleanName = String(rawName || '').trim().toLowerCase();
  if (cleanName) {
    const hit = idx.byName.get(cleanName);
    if (hit) return hit;
  }
  return null;
}

function metricBarColor(pct: number, kind: 'cpu' | 'mem', light: boolean): string {
  if (pct >= 90) return light ? '#FF3B30' : '#FF453A';
  if (pct >= 75) return light ? '#FF9500' : '#FF9F0A';
  if (kind === 'cpu') return light ? '#007AFF' : '#0A84FF';
  return light ? '#5856D6' : '#8E8CFF';
}

function resolveBillingPct(b: GeoHostBillingSummary): number | null {
  if (!b || b.quotaBytes <= 0) return null;
  if (Number.isFinite(b.quotaUsedPct) && b.quotaUsedPct > 0) return b.quotaUsedPct;
  return (b.billedBytes * 100) / b.quotaBytes;
}

/** 生成 3D 地球巡航/悬停卡片内的紧凑主机状态微条（全部经 escapeHtml 转义） */
function buildHostTelemetryMiniHtml(
  hm: GeoHostTelemetry,
  light: boolean,
  dense: boolean
): string {
  const trackBg = light ? 'rgba(15,23,42,0.08)' : 'rgba(255,255,255,0.11)';
  const mutedFg = light ? '#64748b' : '#94a3b8';
  const valFg = light ? '#1e293b' : '#e2e8f0';
  const borderCol = light ? 'rgba(15,23,42,0.07)' : 'rgba(255,255,255,0.09)';
  const isStale = !hm.online || Boolean(hm.stale);

  if (isStale) {
    const label = !hm.online ? '节点离线' : '遥测过期';
    const seen = hm.lastSeenMs ? ` · ${fmtRelativeTime(hm.lastSeenMs)}` : '';
    return `<div style="margin-top:3px;font-size:9.5px;color:${mutedFg};font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escapeHtml(label + seen)}</div>`;
  }

  const hasCpu = typeof hm.cpuPct === 'number' && Number.isFinite(hm.cpuPct);
  const hasMem = typeof hm.memPct === 'number' && Number.isFinite(hm.memPct);
  const hasBw =
    (typeof hm.txBps === 'number' && Number.isFinite(hm.txBps)) ||
    (typeof hm.rxBps === 'number' && Number.isFinite(hm.rxBps));
  const hasUp = typeof hm.uptimeSec === 'number' && Number.isFinite(hm.uptimeSec) && hm.uptimeSec > 0;

  if (!hasCpu && !hasMem && !hasBw && !hasUp && !hm.billing) return '';

  if (dense) {
    const parts: string[] = [];
    if (hasCpu) {
      parts.push(`CPU <b style="color:${valFg};font-weight:600">${hm.cpuPct!.toFixed(0)}%</b>`);
    }
    if (hasMem) {
      parts.push(`RAM <b style="color:${valFg};font-weight:600">${hm.memPct!.toFixed(0)}%</b>`);
    }
    if (hasBw) {
      parts.push(`↑${escapeHtml(fmtBps(hm.txBps))} ↓${escapeHtml(fmtBps(hm.rxBps))}`);
    }
    if (hm.billing) {
      const qPct = resolveBillingPct(hm.billing);
      if (qPct !== null) {
        parts.push(`流量 ${qPct >= 100 ? qPct.toFixed(0) : qPct.toFixed(0)}%`);
      }
    }
    return `<div style="margin-top:2px;padding-left:10px;font-size:9.5px;line-height:1.3;color:${mutedFg};font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-variant-numeric:tabular-nums;white-space:nowrap;overflow:hidden;text-overflow:ellipsis">${parts.join(' <span style="opacity:.45">·</span> ')}</div>`;
  }

  const cpuVal = hasCpu ? Math.max(0, Math.min(100, hm.cpuPct!)) : 0;
  const memVal = hasMem ? Math.max(0, Math.min(100, hm.memPct!)) : 0;
  const barsHtml =
    hasCpu || hasMem
      ? `<div style="display:grid;grid-template-columns:1fr 1fr;gap:8px;margin-top:5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-variant-numeric:tabular-nums">
          <div>
            <div style="display:flex;justify-content:space-between;align-items:baseline;font-size:9.5px;margin-bottom:2.5px">
              <span style="color:${mutedFg}">CPU</span>
              <span style="color:${valFg};font-weight:600">${hasCpu ? `${hm.cpuPct!.toFixed(1)}%` : '—'}</span>
            </div>
            <div style="height:4px;border-radius:99px;background:${trackBg};overflow:hidden">
              <div style="height:100%;width:${cpuVal.toFixed(1)}%;border-radius:99px;background:${metricBarColor(cpuVal, 'cpu', light)}"></div>
            </div>
          </div>
          <div>
            <div style="display:flex;justify-content:space-between;align-items:baseline;font-size:9.5px;margin-bottom:2.5px">
              <span style="color:${mutedFg}">RAM</span>
              <span style="color:${valFg};font-weight:600">${hasMem ? `${hm.memPct!.toFixed(1)}%` : '—'}</span>
            </div>
            <div style="height:4px;border-radius:99px;background:${trackBg};overflow:hidden">
              <div style="height:100%;width:${memVal.toFixed(1)}%;border-radius:99px;background:${metricBarColor(memVal, 'mem', light)}"></div>
            </div>
          </div>
        </div>`
      : '';

  const bwText = hasBw ? `↑ ${escapeHtml(fmtBps(hm.txBps))} · ↓ ${escapeHtml(fmtBps(hm.rxBps))}` : '';
  const upText = hasUp ? `Up ${escapeHtml(fmtUptime(hm.uptimeSec))}` : '';
  const footHtml =
    bwText || upText
      ? `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-top:5px;padding-top:4px;border-top:1px solid ${borderCol};font-size:9.5px;color:${mutedFg};font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-variant-numeric:tabular-nums">
          <span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${bwText}</span>
          <span style="flex-shrink:0">${upText}</span>
        </div>`
      : '';

  let billingHtml = '';
  if (hm.billing) {
    const qPct = resolveBillingPct(hm.billing);
    const qCol =
      qPct !== null && qPct >= 95
        ? light ? '#D70015' : '#FF453A'
        : qPct !== null && qPct >= 80
          ? light ? '#B25000' : '#FF9F0A'
          : light ? '#007AFF' : '#64B5FF';
    const quotaText =
      qPct !== null
        ? ` / ${escapeHtml(fmtBytes(hm.billing.quotaBytes))} <span style="color:${qCol};font-weight:600">(${qPct >= 100 ? qPct.toFixed(0) : qPct.toFixed(1)}%)</span>`
        : '';
    billingHtml = `<div style="display:flex;align-items:center;justify-content:space-between;gap:6px;margin-top:3px;font-size:9.5px;color:${mutedFg};font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-variant-numeric:tabular-nums">
      <span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">流量 ${escapeHtml(fmtBytes(hm.billing.billedBytes))}${quotaText}</span>
      <span style="flex-shrink:0">95th ${hm.billing.billedP95Mbps.toFixed(1)}M</span>
    </div>`;
  }

  return `${barsHtml}${footHtml}${billingHtml}`;
}

function fmtRawCompactMsValue(
  val: number,
  loss = 0,
  status = '',
  suppressAlert = false
): StackBadgeMetric {
  if (!Number.isFinite(val) || val <= 0) {
    return { text: '—', color: '#94a3b8' };
  }
  const color = latencyColor(val, loss, status, suppressAlert);
  const text = fmtLatency(val, loss, status).replace(/\s+ms$/i, 'ms');
  return { text, color };
}

function fmtCompactMsValue(
  val: number,
  loss = 0,
  status = '',
  suppressAlert = false
): { text: string; color: string } {
  const m = fmtRawCompactMsValue(val, loss, status, suppressAlert);
  return { text: escapeHtml(m.text), color: m.color };
}

function fmtRawCompactStackRtt(pt: GeoNodePoint): StackBadgeMetric {
  const val = Number(pt.metricMs ?? pt.p50Ms ?? pt.meanMs ?? pt.p95Ms ?? 0);
  const loss = Number(pt.lossPct ?? 0);
  const status = String(pt.status || '');
  const suppressAlert = Boolean(pt.health?.suppressed);
  const color = latencyColor(val, loss, status, suppressAlert);
  const text = fmtLatency(val, loss, status).replace(/\s+ms$/i, 'ms');
  return { text, color };
}

function fmtCompactStackRtt(pt: GeoNodePoint): { text: string; color: string } {
  const m = fmtRawCompactStackRtt(pt);
  return { text: escapeHtml(m.text), color: m.color };
}

function pickBackboneNodeMs(
  node: BackboneNodeData,
  metricLabel: 'P50' | 'P95' | 'MAX',
  stack: 'all' | 'v4' | 'v6' = 'all'
): number {
  return pickBackboneMetricMs(node, metricLabel, stack);
}

function pickBackboneEdgeMs(edge: BackboneEdgeData, metricLabel: 'P50' | 'P95' | 'MAX'): number {
  if (metricLabel === 'P95') return Number(edge.p95_ms || edge.p50_ms || 0);
  if (metricLabel === 'MAX') return Number(edge.max_ms || edge.p95_ms || edge.p50_ms || 0);
  return Number(edge.p50_ms || edge.p95_ms || 0);
}

function makeRegionKey(iata: string | undefined, lat: number, lon: number): string {
  const code = String(iata || '').trim().toUpperCase();
  if (code) return `iata:${code}`;
  return `geo:${lat.toFixed(1)},${lon.toFixed(1)}`;
}

function pickWorstTargetSub(list: ReadonlyArray<GeoNodePoint>): GeoNodePoint {
  let best = list[0];
  let bestState = effectiveAlertState(best.health);
  for (let i = 1; i < list.length; i++) {
    const cur = list[i];
    const curState = effectiveAlertState(cur.health);
    if (compareHealthState(curState, bestState) > 0) {
      best = cur;
      bestState = curState;
    }
  }
  return best;
}

/** 挑选代表 3D 飞线物理流态的子目标：未抑制的真实告警优先，其次按 flow_state || state 最严重者 */
function pickFlowTargetSub(list: ReadonlyArray<GeoNodePoint>): GeoNodePoint {
  const alertWorst = pickWorstTargetSub(list);
  if (isAlertState(effectiveAlertState(alertWorst.health))) {
    return alertWorst;
  }
  const flowOf = (pt: GeoNodePoint): LinkHealthState => {
    const fs = normalizeHealthState(pt.health?.flow_state);
    return fs !== 'unknown' ? fs : normalizeHealthState(pt.health?.state);
  };
  let best = list[0];
  let bestFlow = flowOf(best);
  for (let i = 1; i < list.length; i++) {
    const cur = list[i];
    const curFlow = flowOf(cur);
    const cmp = compareHealthState(curFlow, bestFlow);
    if (
      cmp > 0 ||
      (cmp === 0 &&
        ((cur.health?.stretch ?? 0) > (best.health?.stretch ?? 0) ||
          (cur.live?.loss_pct ?? 0) > (best.live?.loss_pct ?? 0)))
    ) {
      best = cur;
      bestFlow = curFlow;
    }
  }
  return best;
}

function isBackboneEdgeSuppressed(e: BackboneEdgeData): boolean {
  return Boolean(e.suppressed || e.health?.suppressed);
}

/** 骨干边告警态（被抑制边绝不进入异常态，也不兜底为 outage） */
function resolveBackboneEdgeState(e: BackboneEdgeData): LinkHealthState {
  const raw = normalizeHealthState(e.state ?? e.health?.state);
  if (isBackboneEdgeSuppressed(e)) {
    return raw === 'unknown' ? 'unknown' : 'healthy';
  }
  if (raw !== 'unknown') return raw;
  if (e.loss_pct >= 100 && (!e.p50_ms || e.p50_ms <= 0)) return 'outage';
  return 'unknown';
}

/** 骨干边真实物理流态（不受抑制开关影响，仅用于 3D 飞线物理动效） */
function resolveBackboneEdgeFlowState(e: BackboneEdgeData): LinkHealthState {
  const fs = normalizeHealthState(e.flow_state ?? e.health?.flow_state);
  if (fs !== 'unknown') return fs;
  const raw = normalizeHealthState(e.state ?? e.health?.state);
  if (raw !== 'unknown') return raw;
  if (e.loss_pct >= 100 && (!e.p50_ms || e.p50_ms <= 0)) return 'outage';
  return 'unknown';
}

function resolveBackboneNodeState(n: BackboneNodeData): LinkHealthState {
  if (n.suppressed || n.health?.suppressed) {
    const raw = pickWorstHealthState([n.health?.state, n.worst_state]);
    return raw === 'unknown' ? 'unknown' : 'healthy';
  }
  return pickWorstHealthState([effectiveAlertState(n.health), n.worst_state]);
}

/** 构造标准 SRC → 目标 模式的悬停浮窗（单节点与多节点统一为紧凑 v4/v6 表格格式，可选融合主机指标） */
function buildTargetTooltipHtml(
  t: GeoNodePoint,
  metricLabel: 'P50' | 'P95' | 'MAX',
  light: boolean,
  nowMs: number,
  telemetryIdx?: HostTelemetryIndex | null,
  suppressAlerts = false,
  compactMini: false | 'mini' | 'mobile' = false
): string {
  const rawList = Array.isArray(t.clusterTargets) && t.clusterTargets.length >= 1 ? t.clusterTargets : [t];
  const merged = dedupePhysicalGeoTargets(rawList);
  const tagBg = light ? 'rgba(15,23,42,0.06)' : 'rgba(255,255,255,0.10)';
  const tagFg = light ? '#475569' : '#94a3b8';
  const sepCol = light ? 'rgba(15,23,42,0.07)' : 'rgba(255,255,255,0.09)';
  const iata = String(t.iata || '').trim().toUpperCase();
  const titleMain = escapeHtml(
    iata || (merged.length >= 2 ? merged[0].name : merged[0]?.name || t.name)
  );
  const titleCount = escapeHtml(`${merged.length} 个节点`);
  const visibleMerged = merged.slice(0, compactMini === 'mobile' ? 2 : compactMini === 'mini' ? 4 : 6);
  const denseTelemetry = Boolean(compactMini) || visibleMerged.length >= 3;

  const rows = visibleMerged.map((m, rIdx) => {
    const fam = String(m.primary.family || '').trim().toLowerCase();
    const v4 = m.v4
      ? fmtCompactStackRtt(m.v4)
      : !m.v6 && fam === 'ipv4'
        ? fmtCompactStackRtt(m.primary)
        : null;
    const v6 = m.v6
      ? fmtCompactStackRtt(m.v6)
      : !m.v4 && fam === 'ipv6'
        ? fmtCompactStackRtt(m.primary)
        : null;
    const fallback = !v4 && !v6 ? fmtCompactStackRtt(m.primary) : null;
    const metricHtml = compactMini
      ? `<span style="display:inline-flex;align-items:center;gap:4px;flex-shrink:0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:9.5px;font-variant-numeric:tabular-nums">${
          v4 ? `<b style="color:${v4.color}">${v4.text}</b>` : ''
        }${v4 && v6 ? `<span style="opacity:.35">/</span>` : ''}${
          v6 ? `<b style="color:${v6.color}">${v6.text}</b>` : ''
        }${!v4 && !v6 && fallback ? `<b style="color:${fallback.color}">${fallback.text}</b>` : ''}</span>`
      : buildUnifiedStackMetricHtml(v4, v6, fallback, tagBg, tagFg);
    const worstPt = pickWorstTargetSub([m.v4, m.v6, m.primary].filter((x): x is GeoNodePoint => Boolean(x)));
    const st = suppressAlerts ? 'healthy' : effectiveAlertState(worstPt.health);
    const hm = compactMini ? null : lookupHostTelemetry(telemetryIdx, m.primary.targetHostId || m.primary.id, m.name);
    const showAlertDot = !suppressAlerts && (isAlertState(st) || st === 'recovering');
    const onlineDotCol = hm
      ? hm.online && !hm.stale
        ? light ? '#34C759' : '#30D158'
        : '#8E8E93'
      : '';
    const dotCol = showAlertDot ? healthStateColor(st, light) : onlineDotCol;
    const dotHtml = dotCol
      ? `<span style="width:${compactMini ? 5 : 6}px;height:${compactMini ? 5 : 6}px;border-radius:99px;background:${dotCol};display:inline-block;flex-shrink:0${hm && hm.online && !hm.stale && !showAlertDot ? ';box-shadow:0 0 6px rgba(48,209,88,0.5)' : ''}"></span>`
      : '';
    const traceTag = m.entries.some(entry => entry.traceFamilies?.length)
      ? '<span class="hm-mtr-tag">MTR</span>'
      : '';
    const scoreHtml =
      !compactMini && hm && hm.online && !hm.stale && typeof hm.healthScore === 'number' && hm.healthScore > 0 && !denseTelemetry
        ? `<span style="font-size:10px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-weight:700;color:${healthColor(hm.healthScore)};flex-shrink:0">${hm.healthScore.toFixed(0)}</span>`
        : '';
    const telHtml = !compactMini && hm ? buildHostTelemetryMiniHtml(hm, light, denseTelemetry) : '';
    const rowPad = compactMini
      ? rIdx > 0 ? 'margin-top:2px' : ''
      : !denseTelemetry && telHtml && rIdx > 0
        ? `margin-top:6px;padding-top:6px;border-top:1px solid ${sepCol}`
        : 'margin-top:3.5px';
    return `<div style="${rowPad}">
      <div style="display:flex;align-items:center;justify-content:space-between;gap:${compactMini ? 6 : 10}px;font-size:${compactMini ? '10px' : '11px'};line-height:1.3">
        <span style="display:inline-flex;align-items:center;gap:${compactMini ? 4 : 5}px;overflow:hidden;min-width:0">${dotHtml}<span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0;font-weight:${hm ? '600' : '500'}">${escapeHtml(m.name)}</span>${traceTag}${scoreHtml}</span>
        ${metricHtml}
      </div>${telHtml}
    </div>`;
  });

  const worstAll = pickWorstTargetSub(rawList);
  const worstState = suppressAlerts ? 'healthy' : effectiveAlertState(worstAll.health);
  let alertSummary = '';
  if (!suppressAlerts && (isAlertState(worstState) || worstState === 'recovering') && worstAll.health) {
    const meta = healthStateMeta(worstState);
    const col = light ? meta.lightColor : meta.darkColor;
    const parts: string[] = [];
    if (worstState === 'outage') {
      parts.push('实时网络中断');
    } else if (worstAll.live && worstAll.live.samples > 0) {
      parts.push(`实时 ${worstAll.live.p50_ms.toFixed(0)}ms`);
      if (worstAll.health.ratio && worstAll.health.ratio >= 1.15) {
        parts.push(`×${worstAll.health.ratio.toFixed(1)}`);
      }
      if (worstAll.live.jitter_ms >= 5) {
        parts.push(`抖动 ±${Math.round(worstAll.live.jitter_ms)}ms`);
      }
      if (worstAll.live.loss_pct >= 0.5 || worstState === 'lossy') {
        parts.push(`PLR ${worstAll.live.loss_pct.toFixed(1)}%`);
      }
    }
    const dur =
      isAlertState(worstState) && worstAll.health.started_at_ms && nowMs > 0
        ? formatDurationSince(worstAll.health.started_at_ms, nowMs)
        : '';
    if (dur) parts.push(`持续 ${dur}`);
    alertSummary = `<div style="margin-top:4px;padding-top:3px;border-top:1px solid ${light ? 'rgba(15,23,42,0.07)' : 'rgba(255,255,255,0.09)'};font-size:9.5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;color:${col};display:flex;align-items:center;gap:5px;flex-wrap:wrap">
      <span style="padding:0 4px;border-radius:99px;background:${col}1f;font-weight:600">${escapeHtml(meta.label)}</span>
      <span>${escapeHtml(parts.join(' · '))}</span>
    </div>`;
  }

  const more =
    merged.length > visibleMerged.length
      ? `<div style="opacity:.6;font-size:${compactMini ? '9px' : '10px'};margin-top:2px">另有 ${merged.length - visibleMerged.length} 个${compactMini === 'mobile' ? ' · 点击展开' : '…'}</div>`
      : '';
  if (compactMini) {
    const footHint =
      compactMini === 'mini'
        ? `<div style="margin-top:3px;padding-top:2px;border-top:1px solid ${sepCol};font-size:8.5px;opacity:.52;text-align:right">点击在大图查看</div>`
        : '';
    return `<div style="display:flex;align-items:center;justify-content:space-between;gap:6px;padding-bottom:3px;margin-bottom:2px;border-bottom:1px solid ${sepCol}"><span style="display:inline-flex;align-items:baseline;gap:4px;min-width:0"><span style="font-weight:600;font-size:11px;letter-spacing:-0.01em;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${titleMain}</span><span style="font-size:9px;opacity:.58;font-variant-numeric:tabular-nums;white-space:nowrap">${merged.length} 节点</span></span><span style="font-size:8.5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;opacity:.58;white-space:nowrap">${escapeHtml(metricLabel)}</span></div>${rows.join('')}${more}${footHint}`;
  }
  return `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;padding-bottom:6px;margin-bottom:4px;border-bottom:1px solid ${sepCol}"><span style="display:inline-flex;align-items:baseline;gap:6px;min-width:0"><span style="font-weight:600;font-size:12.5px;letter-spacing:-0.015em;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${titleMain}</span><span style="font-size:10.5px;font-weight:400;opacity:.58;font-variant-numeric:tabular-nums;white-space:nowrap">${titleCount}</span></span><span style="font-size:9.5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;opacity:.62;font-weight:500;white-space:nowrap">${escapeHtml(metricLabel)}</span></div>${rows.join('')}${more}${alertSummary}`;
}

interface BackboneCluster {
  key: string;
  nodeId: string;
  iata: string;
  label: string;
  lat: number;
  lon: number;
  nodes: BackboneNodeData[];
  avgMs: number;
  avgLoss: number;
}

/** 构造无源「全球骨干」预览态浮窗（单节点与多节点统一为紧凑 v4/v6 表格格式，可选融合主机指标） */
function buildBackboneClusterTooltipHtml(
  cluster: BackboneCluster,
  metricLabel: 'P50' | 'P95' | 'MAX',
  light: boolean,
  suppressedNodeIds?: ReadonlySet<string>,
  telemetryIdx?: HostTelemetryIndex | null,
  suppressAlerts = false,
  compactMini = false
): string {
  const tagBg = light ? 'rgba(15,23,42,0.06)' : 'rgba(255,255,255,0.10)';
  const tagFg = light ? '#475569' : '#94a3b8';
  const sepCol = light ? 'rgba(15,23,42,0.07)' : 'rgba(255,255,255,0.09)';
  const list = cluster.nodes;
  const titleMain = escapeHtml(
    cluster.iata || (list.length >= 2 ? list[0].name : list[0]?.name || cluster.label)
  );
  const titleCount = escapeHtml(`${list.length} 个节点`);
  // 手机行内简版浮窗最多展示 2 个代表节点（省略 CPU/RAM 第二行），防止挡住整个地球；点击后 P4 浮窗展示全部节点与遥测
  const visible = list.slice(0, compactMini ? 2 : 6);
  const denseTelemetry = compactMini || visible.length >= 3;
  const hasAnyRtt = visible.some((n) => pickBackboneNodeMs(n, metricLabel, 'all') > 0);

  const rows = visible.map((n, rIdx) => {
    const v4Val = pickBackboneNodeMs(n, metricLabel, 'v4');
    const v6Val = pickBackboneNodeMs(n, metricLabel, 'v6');
    const allVal = pickBackboneNodeMs(n, metricLabel, 'all');
    const loss = Number(n.avg_loss_pct ?? 0);
    const nState = suppressAlerts ? 'healthy' : resolveBackboneNodeState(n);
    const showAlertDot = !suppressAlerts && (isAlertState(nState) || nState === 'recovering');
    const suppressLoss =
      suppressAlerts ||
      (!isAlertState(nState) &&
        Boolean(n.suppressed || n.health?.suppressed || suppressedNodeIds?.has(n.id)));
    const v4 = v4Val > 0 ? fmtCompactMsValue(v4Val, loss, '', suppressLoss) : null;
    const v6 = v6Val > 0 ? fmtCompactMsValue(v6Val, loss, '', suppressLoss) : null;
    const fallback = !v4 && !v6 && allVal > 0 ? fmtCompactMsValue(allVal, loss, '', suppressLoss) : null;
    const metricHtml =
      v4 || v6 || fallback
        ? compactMini
          ? `<span style="display:inline-flex;align-items:center;gap:3.5px;flex-shrink:0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:9.5px;font-variant-numeric:tabular-nums">${
              v4 ? `<b style="color:${v4.color}">${v4.text}</b>` : ''
            }${v4 && v6 ? `<span style="opacity:.35">/</span>` : ''}${
              v6 ? `<b style="color:${v6.color}">${v6.text}</b>` : ''
            }${!v4 && !v6 && fallback ? `<b style="color:${fallback.color}">${fallback.text}</b>` : ''}</span>`
          : buildUnifiedStackMetricHtml(v4, v6, fallback, tagBg, tagFg)
        : '';
    const hm = lookupHostTelemetry(telemetryIdx, n.id, n.name);
    const onlineDotCol = hm
      ? hm.online && !hm.stale
        ? light ? '#34C759' : '#30D158'
        : '#8E8E93'
      : '';
    // 与 P4 点击浮窗 100% 统一圆点配色：异常态优先显示健康告警色，消除点击前后绿点变橙点跳变
    const dotCol = showAlertDot ? healthStateColor(nState, light) : onlineDotCol;
    const dotGlow = !showAlertDot && hm && hm.online && !hm.stale ? ';box-shadow:0 0 6px rgba(48,209,88,0.5)' : '';
    const dotSize = compactMini ? 5.5 : 7;
    const dotHtml = dotCol
      ? `<span style="width:${dotSize}px;height:${dotSize}px;border-radius:99px;background:${dotCol};display:inline-block;flex-shrink:0${dotGlow}"></span>`
      : '';
    const scoreHtml =
      !compactMini && hm && hm.online && !hm.stale && typeof hm.healthScore === 'number' && hm.healthScore > 0 && !denseTelemetry
        ? `<span style="font-size:10.5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-weight:700;color:${healthColor(hm.healthScore)};flex-shrink:0">${hm.healthScore.toFixed(0)}</span>`
        : '';
    const rightHtml =
      metricHtml ||
      (hm && (!hm.online || hm.stale)
        ? `<span style="font-size:9px;padding:0 4px;border-radius:99px;background:${tagBg};color:${tagFg}">${!hm.online ? '离线' : '过期'}</span>`
        : '');
    const telHtml = !compactMini && hm ? buildHostTelemetryMiniHtml(hm, light, denseTelemetry) : '';
    const rowPad = compactMini
      ? rIdx > 0 ? 'margin-top:2.5px' : ''
      : !denseTelemetry && telHtml && rIdx > 0
        ? `margin-top:6px;padding-top:6px;border-top:1px solid ${sepCol}`
        : rIdx > 0
          ? 'margin-top:4px'
          : '';
    return `<div style="${rowPad}">
      <div style="display:flex;align-items:center;justify-content:space-between;gap:${compactMini ? 6 : 10}px;font-size:${compactMini ? '10px' : '11.5px'};line-height:1.3">
        <span style="display:inline-flex;align-items:center;gap:${compactMini ? 4 : 5.5}px;overflow:hidden;min-width:0">${dotHtml}<span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0;font-weight:${hm ? '600' : '500'}">${escapeHtml(n.name)}</span>${scoreHtml}</span>
        ${rightHtml}
      </div>${telHtml}
    </div>`;
  });

  if (compactMini) {
    const more =
      list.length > visible.length
        ? `<div style="margin-top:3px;padding-top:2px;border-top:1px solid ${sepCol};display:flex;align-items:center;justify-content:space-between;gap:6px;font-size:8.5px;opacity:.58"><span>另有 ${list.length - visible.length} 个节点</span><span>点击展开</span></div>`
        : '';
    const hintLabel = hasAnyRtt ? escapeHtml(metricLabel) : '';
    return `<div style="display:flex;align-items:center;justify-content:space-between;gap:6px;padding-bottom:3px;margin-bottom:2.5px;border-bottom:1px solid ${sepCol}"><span style="display:inline-flex;align-items:baseline;gap:4px;min-width:0"><span style="font-weight:600;font-size:11px;letter-spacing:-0.01em;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${titleMain}</span><span style="font-size:9px;opacity:.58;font-variant-numeric:tabular-nums;white-space:nowrap">${list.length} 节点</span></span>${hintLabel ? `<span style="font-size:8.5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;opacity:.58;white-space:nowrap">${hintLabel}</span>` : ''}</div>${rows.join('')}${more}`;
  }

  const more =
    list.length > 6
      ? `<div style="opacity:.62;font-size:10px;margin-top:4px">另有 ${list.length - 6} 个节点…</div>`
      : '';
  const hintLabel = hasAnyRtt ? `Peer 均 ${escapeHtml(metricLabel)}` : '实时遥测';
  return `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;padding-bottom:6px;margin-bottom:5px;border-bottom:1px solid ${sepCol}"><span style="display:inline-flex;align-items:baseline;gap:6px;min-width:0"><span style="font-weight:600;font-size:12.5px;letter-spacing:-0.015em;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${titleMain}</span><span style="font-size:10.5px;font-weight:400;opacity:.58;font-variant-numeric:tabular-nums;white-space:nowrap">${titleCount}</span></span><span style="font-size:9.5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;opacity:.62;font-weight:500;white-space:nowrap">${hintLabel}</span></div>${rows.join('')}${more}`;
}

/** 若全网 backbone 接口尚未返回，从当前 source + targets 退化构造平等无源骨干图（同样绝不标 SRC） */
function buildFallbackBackbone(
  source: { id?: string; name: string; iata?: string; lat: number; lon: number } | undefined,
  validTargets: GeoNodePoint[]
): BackboneTopologyData | null {
  const flatRaw: GeoNodePoint[] = [];
  for (const t of validTargets) {
    if (Array.isArray(t.clusterTargets) && t.clusterTargets.length > 0) {
      flatRaw.push(...t.clusterTargets);
    } else {
      flatRaw.push(t);
    }
  }
  const merged = dedupePhysicalGeoTargets(flatRaw);
  const nodes: BackboneNodeData[] = [];
  const edges: BackboneEdgeData[] = [];

  const hasSource = Boolean(source && Number.isFinite(source.lat) && Number.isFinite(source.lon) && (source.lat !== 0 || source.lon !== 0));
  const srcId = 'peer:pivot';

  let srcP50Sum = 0;
  let srcP50Cnt = 0;
  let srcP95Sum = 0;
  let srcP95Cnt = 0;
  let srcMaxSum = 0;
  let srcMaxCnt = 0;
  let srcV4P50Sum = 0;
  let srcV4P50Cnt = 0;
  let srcV4P95Sum = 0;
  let srcV4P95Cnt = 0;
  let srcV4MaxSum = 0;
  let srcV4MaxCnt = 0;
  let srcV6P50Sum = 0;
  let srcV6P50Cnt = 0;
  let srcV6P95Sum = 0;
  let srcV6P95Cnt = 0;
  let srcV6MaxSum = 0;
  let srcV6MaxCnt = 0;
  let srcLossSum = 0;
  let srcLossCnt = 0;

  for (let i = 0; i < merged.length; i++) {
    const m = merged[i];
    const ref = m.primary;
    if (!Number.isFinite(ref.lat) || !Number.isFinite(ref.lon) || (ref.lat === 0 && ref.lon === 0)) {
      continue;
    }
    const v4P50 = m.v4 ? Number(m.v4.p50Ms ?? m.v4.meanMs ?? m.v4.p95Ms ?? 0) : 0;
    const v4P95 = m.v4 ? Number(m.v4.p95Ms ?? 0) : 0;
    const v4Max = m.v4 ? Number(m.v4.maxMs ?? m.v4.p95Ms ?? 0) : 0;
    const v6P50 = m.v6 ? Number(m.v6.p50Ms ?? m.v6.meanMs ?? m.v6.p95Ms ?? 0) : 0;
    const v6P95 = m.v6 ? Number(m.v6.p95Ms ?? 0) : 0;
    const v6Max = m.v6 ? Number(m.v6.maxMs ?? m.v6.p95Ms ?? 0) : 0;
    const p50Vals = [v4P50, v6P50].filter((x) => x > 0);
    const p95Vals = [v4P95, v6P95].filter((x) => x > 0);
    const maxVals = [v4Max, v6Max].filter((x) => x > 0);
    const avgP50 = p50Vals.length > 0 ? p50Vals.reduce((a, b) => a + b, 0) / p50Vals.length : Number(ref.p50Ms ?? ref.meanMs ?? ref.p95Ms ?? 0);
    const avgP95 = p95Vals.length > 0 ? p95Vals.reduce((a, b) => a + b, 0) / p95Vals.length : Number(ref.p95Ms ?? 0);
    const avgMax = maxVals.length > 0 ? maxVals.reduce((a, b) => a + b, 0) / maxVals.length : Number(ref.maxMs ?? ref.p95Ms ?? 0);
    const lossVals = [m.v4?.lossPct, m.v6?.lossPct].filter((x): x is number => typeof x === 'number' && Number.isFinite(x));
    const avgLoss = lossVals.length > 0 ? lossVals.reduce((a, b) => a + b, 0) / lossVals.length : Number(ref.lossPct ?? 0);

    const subs = [m.v4, m.v6, ref].filter((x): x is GeoNodePoint => Boolean(x));
    const worstSub = pickWorstTargetSub(subs);
    const flowSub = pickFlowTargetSub(subs);
    const subAlertState = effectiveAlertState(worstSub.health);
    const subSuppressed = !isAlertState(subAlertState) && subs.some((s) => Boolean(s.health?.suppressed));
    const id = `peer:${ref.targetHostId || ref.targetId || ref.id || i}`;
    nodes.push({
      id,
      name: m.name,
      iata: ref.iata,
      region: ref.region,
      lat: ref.lat,
      lon: ref.lon,
      peer_count: hasSource ? 1 : 0,
      avg_p50_ms: avgP50,
      avg_p95_ms: avgP95,
      avg_max_ms: avgMax,
      v4_p50_ms: v4P50 || undefined,
      v4_p95_ms: v4P95 || undefined,
      v4_max_ms: v4Max || undefined,
      v6_p50_ms: v6P50 || undefined,
      v6_p95_ms: v6P95 || undefined,
      v6_max_ms: v6Max || undefined,
      avg_loss_pct: avgLoss,
      live: worstSub.live,
      health: worstSub.health,
      suppressed: subSuppressed || undefined,
    });

    if (hasSource) {
      edges.push({
        from_id: srcId,
        to_id: id,
        p50_ms: avgP50,
        p95_ms: avgP95,
        max_ms: avgMax,
        loss_pct: avgLoss,
        live_p50_ms: flowSub.live?.p50_ms,
        live_loss_pct: flowSub.live?.loss_pct,
        live_jitter_ms: flowSub.live?.jitter_ms,
        state: subAlertState,
        flow_state: flowSub.health?.flow_state,
        suppressed: subSuppressed || undefined,
        expected_rtt_ms: flowSub.health?.expected_rtt_ms,
        stretch: flowSub.health?.stretch,
        live: flowSub.live,
        health: flowSub.health,
      });
      if (avgP50 > 0) { srcP50Sum += avgP50; srcP50Cnt++; }
      if (avgP95 > 0) { srcP95Sum += avgP95; srcP95Cnt++; }
      if (avgMax > 0) { srcMaxSum += avgMax; srcMaxCnt++; }
      if (v4P50 > 0) { srcV4P50Sum += v4P50; srcV4P50Cnt++; }
      if (v4P95 > 0) { srcV4P95Sum += v4P95; srcV4P95Cnt++; }
      if (v4Max > 0) { srcV4MaxSum += v4Max; srcV4MaxCnt++; }
      if (v6P50 > 0) { srcV6P50Sum += v6P50; srcV6P50Cnt++; }
      if (v6P95 > 0) { srcV6P95Sum += v6P95; srcV6P95Cnt++; }
      if (v6Max > 0) { srcV6MaxSum += v6Max; srcV6MaxCnt++; }
      if (Number.isFinite(avgLoss)) { srcLossSum += avgLoss; srcLossCnt++; }
    }
  }

  if (hasSource && source) {
    const dupIdx = nodes.findIndex((n) => n.name === source.name);
    if (dupIdx === -1) {
      nodes.push({
        id: source.id || srcId,
        name: source.name,
        iata: source.iata,
        lat: source.lat,
        lon: source.lon,
        peer_count: merged.length,
        avg_p50_ms: srcP50Cnt > 0 ? srcP50Sum / srcP50Cnt : 0,
        avg_p95_ms: srcP95Cnt > 0 ? srcP95Sum / srcP95Cnt : 0,
        avg_max_ms: srcMaxCnt > 0 ? srcMaxSum / srcMaxCnt : 0,
        v4_p50_ms: srcV4P50Cnt > 0 ? srcV4P50Sum / srcV4P50Cnt : undefined,
        v4_p95_ms: srcV4P95Cnt > 0 ? srcV4P95Sum / srcV4P95Cnt : undefined,
        v4_max_ms: srcV4MaxCnt > 0 ? srcV4MaxSum / srcV4MaxCnt : undefined,
        v6_p50_ms: srcV6P50Cnt > 0 ? srcV6P50Sum / srcV6P50Cnt : undefined,
        v6_p95_ms: srcV6P95Cnt > 0 ? srcV6P95Sum / srcV6P95Cnt : undefined,
        v6_max_ms: srcV6MaxCnt > 0 ? srcV6MaxSum / srcV6MaxCnt : undefined,
        avg_loss_pct: srcLossCnt > 0 ? srcLossSum / srcLossCnt : 0,
      });
    }
  }

  return nodes.length >= 2 ? { nodes, edges } : null;
}

interface GlobeGraphBundle {
  arcs: GlobeArcItem[];
  nodes: GlobeNodeItem[];
  cameraTarget: GlobeCamera;
  clusters?: BackboneCluster[];
  clusterByNodeId?: Map<string, BackboneCluster>;
}

function buildBackboneGraph(
  bb: BackboneTopologyData,
  validTargets: GeoNodePoint[],
  metricLabel: 'P50' | 'P95' | 'MAX',
  light: boolean,
  isCompact: boolean,
  telemetryIdx?: HostTelemetryIndex | null,
  suppressAlerts = false,
  compactMiniTip = false
): GlobeGraphBundle {
  const clusterMap = new Map<string, { iata: string; nodes: BackboneNodeData[]; latSum: number; lonSum: number }>();
  const nodeToClusterKey = new Map<string, string>();

  for (const n of bb.nodes) {
    if (!hasGlobeCoordinates(n)) continue;
    const key = makeRegionKey(n.iata, n.lat, n.lon);
    nodeToClusterKey.set(n.id, key);
    let bucket = clusterMap.get(key);
    if (!bucket) {
      bucket = { iata: String(n.iata || '').trim().toUpperCase(), nodes: [], latSum: 0, lonSum: 0 };
      clusterMap.set(key, bucket);
    }
    if (!bucket.nodes.some((x) => x.id === n.id)) {
      bucket.nodes.push(n);
      bucket.latSum += n.lat;
      bucket.lonSum += n.lon;
    }
  }

  const clusters: BackboneCluster[] = [];
  const clusterByKey = new Map<string, BackboneCluster>();
  for (const [key, b] of clusterMap.entries()) {
    const cnt = Math.max(1, b.nodes.length);
    const msVals = b.nodes.map((n) => pickBackboneNodeMs(n, metricLabel, 'all')).filter((v) => v > 0);
    const avgMs = msVals.length > 0 ? msVals.reduce((a, c) => a + c, 0) / msVals.length : 0;
    const lossVals = b.nodes.map((n) => Number(n.avg_loss_pct ?? 0)).filter((v) => Number.isFinite(v));
    const avgLoss = lossVals.length > 0 ? lossVals.reduce((a, c) => a + c, 0) / lossVals.length : 0;
    const sortedNodes = b.nodes.slice().sort((x, y) => {
      const mx = pickBackboneNodeMs(x, metricLabel, 'all') || 99999;
      const my = pickBackboneNodeMs(y, metricLabel, 'all') || 99999;
      if (Math.abs(mx - my) > 0.01) return mx - my;
      return x.name.localeCompare(y.name);
    });
    const cl: BackboneCluster = {
      key,
      nodeId: `node:${key}`,
      iata: b.iata,
      label: b.iata || sortedNodes[0]?.name || key,
      lat: b.latSum / cnt,
      lon: b.lonSum / cnt,
      nodes: sortedNodes,
      avgMs,
      avgLoss,
    };
    clusters.push(cl);
    clusterByKey.set(key, cl);
  }

  // 聚合地区间无向骨干边（告警态 worstState 与物理流态 worstFlowState 解耦，被抑制边保留动效但严禁亮红）
  const suppressedNodeIds = new Set<string>();
  const edgeAggMap = new Map<
    string,
    {
      a: BackboneCluster;
      b: BackboneCluster;
      p50Sum: number;
      p95Sum: number;
      maxSum: number;
      lossSum: number;
      count: number;
      msCnt: number;
      outageCount: number;
      flowOutageCount: number;
      suppressedCount: number;
      worstState: LinkHealthState;
      worstFlowState: LinkHealthState;
      repFlowIsAlert: boolean;
      repFlow: GlobeArcFlow | null;
      repAlertLiveP50: number;
      repAlertLiveJitter: number;
      repAlertLiveLoss: number;
      repAlertStretch: number;
      repFlowLiveLoss: number;
      repFlowStretch: number;
    }
  >();
  for (const e of bb.edges) {
    const eSup = isBackboneEdgeSuppressed(e);
    if (eSup) {
      suppressedNodeIds.add(e.from_id);
      suppressedNodeIds.add(e.to_id);
    }
    const k1 = nodeToClusterKey.get(e.from_id);
    const k2 = nodeToClusterKey.get(e.to_id);
    if (!k1 || !k2 || k1 === k2) continue;
    const [ka, kb] = k1 < k2 ? [k1, k2] : [k2, k1];
    const ca = clusterByKey.get(ka);
    const cb = clusterByKey.get(kb);
    if (!ca || !cb) continue;
    const sameSpot = Math.abs(ca.lat - cb.lat) < 0.08 && Math.abs(ca.lon - cb.lon) < 0.08;
    if (sameSpot) continue;

    const ek = `${ka}::${kb}`;
    let agg = edgeAggMap.get(ek);
    if (!agg) {
      agg = {
        a: ca,
        b: cb,
        p50Sum: 0,
        p95Sum: 0,
        maxSum: 0,
        lossSum: 0,
        count: 0,
        msCnt: 0,
        outageCount: 0,
        flowOutageCount: 0,
        suppressedCount: 0,
        worstState: 'unknown',
        worstFlowState: 'unknown',
        repFlowIsAlert: false,
        repFlow: null,
        repAlertLiveP50: 0,
        repAlertLiveJitter: 0,
        repAlertLiveLoss: 0,
        repAlertStretch: 0,
        repFlowLiveLoss: 0,
        repFlowStretch: 0,
      };
      edgeAggMap.set(ek, agg);
    }
    agg.count++;
    if (eSup) agg.suppressedCount++;
    const eMs = pickBackboneEdgeMs(e, metricLabel);
    if (eMs > 0) {
      agg.p50Sum += Number(e.p50_ms || eMs);
      agg.p95Sum += Number(e.p95_ms || eMs);
      agg.maxSum += Number(e.max_ms || eMs);
      agg.msCnt++;
    }
    if (Number.isFinite(e.loss_pct)) {
      agg.lossSum += e.loss_pct;
    }

    const liveP50Raw = Number(e.live_p50_ms ?? e.live?.p50_ms ?? 0);
    const liveJitterRaw = Number(e.live_jitter_ms ?? e.live?.jitter_ms ?? 0);
    const liveLossRaw = Number(e.live_loss_pct ?? e.live?.loss_pct ?? e.loss_pct ?? 0);
    const stretchRaw = Number(e.stretch ?? e.health?.stretch ?? 0);
    const safeLiveP50 = Number.isFinite(liveP50Raw) && liveP50Raw > 0 ? liveP50Raw : 0;
    const safeLiveJitter = Number.isFinite(liveJitterRaw) && liveJitterRaw >= 0 ? liveJitterRaw : 0;
    const safeLiveLoss = Number.isFinite(liveLossRaw) && liveLossRaw >= 0 ? liveLossRaw : 0;
    const safeStretch = Number.isFinite(stretchRaw) && stretchRaw > 0 ? stretchRaw : 0;

    // 1) 告警态聚合（严格排除 suppressed 边）
    const eState = resolveBackboneEdgeState(e);
    if (eState === 'outage') agg.outageCount++;
    if (eState !== 'unknown') {
      const cmpAlert = compareHealthState(eState, agg.worstState);
      if (
        cmpAlert > 0 ||
        (cmpAlert === 0 && (safeStretch > agg.repAlertStretch || safeLiveLoss > agg.repAlertLiveLoss))
      ) {
        agg.worstState = eState;
        agg.repAlertLiveP50 = safeLiveP50;
        agg.repAlertLiveJitter = safeLiveJitter;
        agg.repAlertLiveLoss = safeLiveLoss;
        agg.repAlertStretch = safeStretch;
      }
    }

    // 2) 物理流态聚合（未抑制真实告警优先；否则按 flow_state 最严重者驱动 3D 动效并置 suppressAlertVisual）
    const eFlowState = resolveBackboneEdgeFlowState(e);
    if (eFlowState === 'outage') agg.flowOutageCount++;
    if (eFlowState !== 'unknown') {
      const eIsUnsuppressedAlert = !eSup && isAlertState(eState);
      const cmpFlow = compareHealthState(eFlowState, agg.worstFlowState);
      const shouldReplaceFlow =
        !agg.repFlow ||
        (eIsUnsuppressedAlert && !agg.repFlowIsAlert) ||
        (eIsUnsuppressedAlert === agg.repFlowIsAlert &&
          (cmpFlow > 0 ||
            (cmpFlow === 0 && (safeStretch > agg.repFlowStretch || safeLiveLoss > agg.repFlowLiveLoss))));
      if (shouldReplaceFlow) {
        agg.worstFlowState = eFlowState;
        agg.repFlowIsAlert = eIsUnsuppressedAlert;
        agg.repFlowStretch = safeStretch;
        agg.repFlowLiveLoss = safeLiveLoss;
        agg.repFlow = {
          state: eFlowState,
          stretch: safeStretch > 0 ? safeStretch : undefined,
          jitterMs: safeLiveJitter,
          rttMs: safeLiveP50 > 0 ? safeLiveP50 : eMs > 0 ? eMs : undefined,
          lossPct: safeLiveLoss,
          suppressAlertVisual: eSup,
        };
      }
    }
  }

  const nextArcs: GlobeArcItem[] = [];
  for (const [ek, agg] of edgeAggMap.entries()) {
    const p50 = agg.msCnt > 0 ? agg.p50Sum / agg.msCnt : 0;
    const p95 = agg.msCnt > 0 ? agg.p95Sum / agg.msCnt : 0;
    const max = agg.msCnt > 0 ? agg.maxSum / agg.msCnt : 0;
    const loss = agg.count > 0 ? agg.lossSum / agg.count : 0;
    const metricVal = metricLabel === 'P95' ? p95 : metricLabel === 'MAX' ? max : p50;
    const isAllOutage = !suppressAlerts && agg.outageCount > 0 && agg.outageCount === agg.count;
    const isAllFlowOutage = !suppressAlerts && agg.flowOutageCount > 0 && agg.flowOutageCount === agg.count;
    const isOutage = !suppressAlerts && agg.worstState === 'outage';
    const suppressEdgeVisual = suppressAlerts || (!isAlertState(agg.worstState) && agg.suppressedCount > 0);
    const col =
      isAllOutage || isAllFlowOutage
        ? light
          ? '#8E8E93'
          : '#98989D'
        : metricVal > 0
          ? latencyColor(metricVal, loss, '', suppressEdgeVisual)
          : light
            ? '#94a3b8'
            : '#64748b';
    const msFmt = isAllOutage
      ? { text: '中断', color: healthStateColor('outage', light) }
      : isAllFlowOutage && suppressEdgeVisual
        ? { text: '超时', color: light ? '#64748b' : '#94a3b8' }
        : fmtCompactMsValue(metricVal, loss, '', suppressEdgeVisual);
    const subTag = agg.count >= 2 ? ` · ${agg.count} 条互联` : '';
    let liveLine = '';
    if (!suppressAlerts && agg.repFlow && (isAlertState(agg.worstState) || agg.worstState === 'recovering')) {
      const m = healthStateMeta(agg.worstState);
      const sc = light ? m.lightColor : m.darkColor;
      const parts: string[] = [];
      if (isOutage) {
        parts.push(
          agg.count >= 2 && !isAllOutage
            ? `${agg.outageCount}/${agg.count} 条网络中断`
            : '近 3m 网络中断'
        );
      } else {
        if (agg.repAlertLiveP50 > 0) parts.push(`实时 ${agg.repAlertLiveP50.toFixed(0)}ms`);
        if (agg.repAlertLiveJitter >= 5) parts.push(`抖动 ±${Math.round(agg.repAlertLiveJitter)}ms`);
        if (agg.repAlertLiveLoss >= 0.5 || agg.worstState === 'lossy') {
          parts.push(`PLR ${agg.repAlertLiveLoss.toFixed(1)}%`);
        }
        if (agg.repAlertStretch >= 1.25) parts.push(`RTT ×${agg.repAlertStretch.toFixed(2)}`);
      }
      liveLine = `<div style="font-size:10px;margin-top:3px;padding-top:2.5px;border-top:1px solid ${light ? 'rgba(15,23,42,0.07)' : 'rgba(255,255,255,0.09)'};font-family:ui-monospace,SFMono-Regular,Menlo,monospace;color:${sc};display:flex;align-items:center;gap:5px;flex-wrap:wrap">
        <span style="padding:0 4px;border-radius:99px;background:${sc}1f;font-weight:600">${escapeHtml(m.label)}</span>
        <span>${escapeHtml(parts.join(' · '))}</span>
      </div>`;
    }
    const tip = `<div style="font-weight:600;font-size:12px;margin-bottom:2px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escapeHtml(agg.a.label)} ↔ ${escapeHtml(agg.b.label)}</div>
      <div style="font-size:11px;display:flex;align-items:center;gap:7px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-variant-numeric:tabular-nums">
        <span>骨干均 ${escapeHtml(metricLabel)} <b style="color:${msFmt.color}">${msFmt.text}</b></span>
        <span style="opacity:.7">PLR ${loss.toFixed(1)}%${escapeHtml(subTag)}</span>
      </div>${liveLine}`;
    nextArcs.push({
      id: `bb-arc:${ek}`, continuous: true,
      from: { lon: agg.a.lon, lat: agg.a.lat },
      to: { lon: agg.b.lon, lat: agg.b.lat },
      endpoints: [agg.a.nodeId, agg.b.nodeId],
      color: col,
      width: isCompact ? 1.2 : 1.55,
      opacity: light ? 0.78 : 0.74,
      animated: !isCompact,
      trail: !isCompact,
      flow: agg.repFlow
        ? suppressAlerts
          ? { ...agg.repFlow, state: 'healthy', suppressAlertVisual: true }
          : agg.repFlow
        : undefined,
      tooltipHtml: tip,
    });
  }

  const nextNodes: GlobeNodeItem[] = clusters.map((cl) => {
    const nodeWorst = suppressAlerts
      ? 'healthy'
      : pickWorstHealthState(cl.nodes.map((n) => resolveBackboneNodeState(n)));
    const clusterSuppress =
      suppressAlerts ||
      (!isAlertState(nodeWorst) &&
        cl.nodes.some((n) => Boolean(n.suppressed || n.health?.suppressed || suppressedNodeIds.has(n.id))));
    const allOffline =
      Boolean(telemetryIdx) &&
      cl.nodes.length > 0 &&
      cl.nodes.every((n) => {
        const hm = lookupHostTelemetry(telemetryIdx, n.id, n.name);
        return hm ? !hm.online : false;
      });
    const col = allOffline
      ? '#8E8E93'
      : cl.avgMs > 0
        ? latencyColor(cl.avgMs, cl.avgLoss, '', clusterSuppress)
        : light
          ? '#007AFF'
          : '#38BDF8';
    const matchedTarget = validTargets.find((t) => {
      if (cl.iata && t.iata && t.iata.trim().toUpperCase() === cl.iata) return true;
      return Math.abs(t.lat - cl.lat) < 0.25 && Math.abs(t.lon - cl.lon) < 0.25;
    });
    const isCrit = !suppressAlerts && isCriticalOrOutage(nodeWorst);
    const statusRingColor =
      !suppressAlerts && isSevereState(nodeWorst) ? healthStateColor(nodeWorst, light) : undefined;
    return {
      id: cl.nodeId,
      lon: cl.lon,
      lat: cl.lat,
      label: cl.label,
      labelTone: 'default',
      color: col,
      size: cl.nodes.length >= 2 ? (isCompact ? 4.4 : 5.4) : isCompact ? 3.8 : 4.7,
      pulse: isCrit && !isCompact,
      pulseHz: isCrit ? 0.5 : undefined,
      statusRingColor,
      priority: cl.nodes.length >= 2 ? 20 + Math.min(20, cl.nodes.length * 4) : 10,
      tooltipHtml: buildBackboneClusterTooltipHtml(
        cl,
        metricLabel,
        light,
        suppressedNodeIds,
        telemetryIdx,
        suppressAlerts,
        compactMiniTip
      ),
      data: matchedTarget,
    };
  });

  const plan = planGlobeShowcaseRoute(clusters.map((c) => ({ lon: c.lon, lat: c.lat })));
  const first = plan.order.length > 0 ? clusters[plan.order[0]] : clusters[0];
  const cam: GlobeCamera = first
    ? {
        lon: normalizeLon(first.lon + 6),
        lat: clampLat(Math.max(-30, Math.min(40, first.lat * 0.72))),
        zoom: plan.focusZoom,
      }
    : { lon: 115, lat: 28, zoom: plan.focusZoom };

  const clusterByNodeId = new Map<string, BackboneCluster>();
  for (const cl of clusters) {
    clusterByNodeId.set(cl.nodeId, cl);
  }
  return { arcs: nextArcs, nodes: nextNodes, cameraTarget: cam, clusters, clusterByNodeId };
}

interface PickerNodeRow {
  key: string;
  targetLineKey?: string;
  name: string;
  sourceId: string | null;
  hostId?: string;
  lat?: number;
  lon?: number;
  worstState?: LinkHealthState;
  isCurrent: boolean;
  hasChinaNet?: boolean;
  v4: StackBadgeMetric | null;
  v6: StackBadgeMetric | null;
  fallback: StackBadgeMetric | null;
  telemetry?: GeoHostTelemetry | null;
}

interface PinnedCityPicker {
  uid: string;
  iata: string;
  label: string;
  x: number;
  y: number;
  boxW: number;
  boxH: number;
  anchorRect?: GlobeSelectAnchorRect;
  avoidRect?: GlobeAvoidRect;
  metricHint: string;
  items: PickerNodeRow[];
}

function matchSourceOption(
  sources: SourcePickerOption[],
  rawId: string | undefined,
  name: string | undefined
): SourcePickerOption | null {
  const idClean = String(rawId || '').replace(/^peer:/, '').trim();
  if (idClean) {
    const byId = sources.find((s) => s.id === idClean);
    if (byId) return byId;
    if (idClean.startsWith('pub_') || idClean.startsWith('ptgt_')) return null;
  }
  const nameClean = String(name || '').trim().toLowerCase();
  if (nameClean) {
    const byName = sources.find((s) => s.name.trim().toLowerCase() === nameClean);
    if (byName) return byName;
  }
  return null;
}

function computePopoverPosition(
  x: number,
  y: number,
  boxW: number,
  boxH: number,
  rowCount: number,
  isCompact: boolean,
  hasAnyTelemetry = false,
  anchorRect?: GlobeSelectAnchorRect,
  avoidRect?: GlobeAvoidRect,
  label?: string
): {
  left: number;
  top: number;
  bottom?: number;
  width: number;
  side: GlobeFloatSide;
  maxListHeight?: number;
} {
  const pad = isCompact ? 6 : 10;
  const targetW = isCompact
    ? Math.min(268, Math.max(196, boxW - 12))
    : Math.min(
        Math.max(240, boxW - 16),
        Math.min(388, Math.max(324, anchorRect ? Math.max(368, Math.round(anchorRect.width + 18)) : 376))
      );
  // 展开后的每一行都含操作栏。把列表内边距和行间距算入高度，靠近地图底边时向上让出空间。
  const rowH = isCompact ? 62 : hasAnyTelemetry ? 156 : 88;
  const maxH = isCompact ? Math.max(116, boxH - 12) : Math.min(430, Math.max(200, boxH - 20));
  const estH = Math.min(maxH, (isCompact ? 74 : 96) + Math.max(1, rowCount) * rowH);

  const effAvoid =
    avoidRect ??
    estimateNodeAvoidRect(x, y, label, {
      compact: isCompact,
      cx: boxW * 0.5,
      globeR: Math.max(40, Math.min(boxW * (isCompact ? 0.45 : 0.485), boxH * (isCompact ? 0.44 : 0.475))),
    });

  if (isCompact) {
    const placed = placeAnchoredPopoverBox(x, y, boxW, boxH, targetW, estH, effAvoid, anchorRect, {
      pad,
      gapX: 8,
      gapY: 8,
      preferRightMaxRatio: 0.55,
      verticalAlignRatio: 0.5,
    });
    return { left: placed.left, top: placed.top, width: targetW, side: placed.side };
  }

  // 若点击源自当前展示的 P3 巡航/悬停卡，优先保持在节点+小标签同侧原地平滑生长（左侧卡片贴右缘向左生长，防止变宽后遮挡小标签）；
  // 若直接点击节点或小地图联动居中弹出，自动避让节点圆点与 IATA 小标签胶囊
  const placed = placeAnchoredPopoverBox(x, y, boxW, boxH, targetW, estH, effAvoid, anchorRect, {
    pad,
    gapX: 12,
    gapY: 12,
    topSafe: 52,
    topSafeRightWidth: 196,
    preferRightMaxRatio: 0.56,
    verticalOffset: -22,
  });

  if (placed.side === 'top' && !placed.fallbackOverlap) {
    const bottomEdge = Math.min(boxH - pad, effAvoid.top - 12);
    const availH = bottomEdge - pad;
    return {
      left: placed.left,
      top: Math.max(pad, bottomEdge - estH),
      bottom: Math.max(pad, boxH - bottomEdge),
      width: targetW,
      side: placed.side,
      maxListHeight: Math.max(96, Math.min(328, Math.floor(availH - 76))),
    };
  }
  if (placed.side === 'bottom' && !placed.fallbackOverlap) {
    const availH = boxH - pad - placed.top;
    return {
      left: placed.left,
      top: placed.top,
      width: targetW,
      side: placed.side,
      maxListHeight: Math.max(96, Math.min(328, Math.floor(availH - 76))),
    };
  }
  return { left: placed.left, top: placed.top, width: targetW, side: placed.side };
}

interface AnimatedCityPickerOverlayProps {
  picker: PinnedCityPicker | null;
  sourcePicker?: WorldGeoSourcePickerConfig;
  telemetryIdx: HostTelemetryIndex | null;
  light: boolean;
  suppressAlerts: boolean;
  compactBox: boolean;
  prefersReducedMotion: boolean;
  onSelectSourceItem: (item: PickerNodeRow) => void;
  onInspectSource?: () => void;
  targetByKey: ReadonlyMap<string, GeoNodePoint>;
  onSelectTarget?: (target: GeoNodePoint) => void;
  onSelectTrace?: (target: GeoNodePoint) => void;
  routeTargetId?: string;
  insetTop?: number;
  onOpenChinaNet?: (hostId: string) => void;
  onOpenHostDetail?: (hostId: string) => void;
  onClose: () => void;
  onExitingChange?: (exiting: boolean) => void;
}

const PICKER_EXIT_MS = 185;
const PICKER_EASE = 'cubic-bezier(0.22, 1, 0.36, 1)';

/** 统一 P3 → P4 平滑形变展开/收起浮窗（支持 FLIP 原地生长、操作栏手风琴展开、以及无遥测节点如 PEK 完整显示「设为观测源」按钮） */
const AnimatedCityPickerOverlay: React.FC<AnimatedCityPickerOverlayProps> = React.memo(({
  picker,
  sourcePicker,
  telemetryIdx,
  light,
  suppressAlerts,
  compactBox,
  prefersReducedMotion,
  onSelectSourceItem,
  onInspectSource,
  targetByKey,
  onSelectTarget, onSelectTrace, routeTargetId, insetTop = 0,
  onOpenChinaNet,
  onOpenHostDetail,
  onClose,
  onExitingChange,
}) => {
  const [rendered, setRendered] = useState<PinnedCityPicker | null>(picker);
  const [phase, setPhase] = useState<'from' | 'open' | 'closing'>(picker ? 'open' : 'closing');
  const [flipTransform, setFlipTransform] = useState<string>('translate3d(0px, 0px, 0px) scale(1, 1)');
  const [transformOrigin, setTransformOrigin] = useState<string>('top left');
  const cardRef = useRef<HTMLDivElement | null>(null);
  const exitTimerRef = useRef<number | null>(null);
  const rafRef = useRef<number | null>(null);
  const prevUidRef = useRef<string>('');

  const clearPending = () => {
    if (exitTimerRef.current !== null) {
      window.clearTimeout(exitTimerRef.current);
      exitTimerRef.current = null;
    }
    if (rafRef.current !== null) {
      cancelAnimationFrame(rafRef.current);
      rafRef.current = null;
    }
  };

  useEffect(() => () => clearPending(), []);

  useLayoutEffect(() => {
    clearPending();
    if (!picker) {
      if (!rendered) {
        onExitingChange?.(false);
        return;
      }
      if (prefersReducedMotion) {
        setRendered(null);
        prevUidRef.current = '';
        onExitingChange?.(false);
        return;
      }
      onExitingChange?.(true);
      setPhase('closing');
      exitTimerRef.current = window.setTimeout(() => {
        exitTimerRef.current = null;
        setRendered(null);
        prevUidRef.current = '';
        onExitingChange?.(false);
      }, PICKER_EXIT_MS);
      return;
    }

    onExitingChange?.(false);
    const isSame = prevUidRef.current === picker.uid;
    prevUidRef.current = picker.uid;
    setRendered(picker);

    if (prefersReducedMotion || isSame) {
      setFlipTransform('translate3d(0px, 0px, 0px) scale(1, 1)');
      setPhase('open');
      return;
    }

    const hasAnyTel = picker.items.some((it) =>
      Boolean(lookupHostTelemetry(telemetryIdx, it.sourceId || it.hostId, it.name) || it.telemetry)
    );
    const targetBox = computePopoverPosition(
      picker.x,
      picker.y,
      picker.boxW,
      picker.boxH,
      picker.items.length,
      compactBox,
      hasAnyTel,
      picker.anchorRect,
      picker.avoidRect,
      picker.iata || picker.label
    );

    if (picker.anchorRect && !compactBox) {
      const ar = picker.anchorRect;
      const dx = ar.left - targetBox.left;
      const dy = ar.top - targetBox.top;
      const sx = Math.max(0.88, Math.min(1.04, ar.width / Math.max(1, targetBox.width)));
      setTransformOrigin('top left');
      setFlipTransform(`translate3d(${dx.toFixed(1)}px, ${dy.toFixed(1)}px, 0px) scale(${sx.toFixed(3)}, 0.96)`);
    } else {
      const ox = Math.max(0, Math.min(targetBox.width, picker.x - targetBox.left));
      const oy = Math.max(0, Math.min(160, picker.y - targetBox.top));
      setTransformOrigin(`${ox.toFixed(0)}px ${oy.toFixed(0)}px`);
      setFlipTransform('translate3d(0px, 7px, 0px) scale(0.92, 0.92)');
    }
    setPhase('from');

    rafRef.current = requestAnimationFrame(() => {
      rafRef.current = requestAnimationFrame(() => {
        rafRef.current = null;
        setPhase('open');
      });
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [picker, compactBox, prefersReducedMotion]);

  if (!rendered || !sourcePicker) return null;

  const hasAnyTelemetry = rendered.items.some((it) =>
    Boolean(lookupHostTelemetry(telemetryIdx, it.sourceId || it.hostId, it.name) || it.telemetry)
  );
  const pos = computePopoverPosition(
    rendered.x,
    rendered.y,
    rendered.boxW,
    rendered.boxH,
    rendered.items.length,
    compactBox,
    hasAnyTelemetry,
    rendered.anchorRect,
    rendered.avoidRect,
    rendered.iata || rendered.label
  );
  const hasSelectable = rendered.items.some((it) => Boolean(it.sourceId));
  const safeTop = Math.min(insetTop, Math.max(0, rendered.boxH - 180));
  const bottom = pos.bottom !== undefined ? Math.min(pos.bottom, Math.max(8, rendered.boxH - safeTop - 180)) : undefined;
  const top = Math.max(safeTop, Math.min(pos.top, rendered.boxH - 180));
  const listHeight = Math.min(pos.maxListHeight ?? (compactBox ? 126 : 328),
    Math.max(96, rendered.boxH - (bottom === undefined ? top : bottom + safeTop) - 84));
  const isOpen = phase === 'open';
  const isClosing = phase === 'closing';
  const hasMorphAnchor = Boolean(rendered.anchorRect && !compactBox);

  const outerTransform = isOpen
    ? 'translate3d(0px, 0px, 0px) scale(1, 1)'
    : isClosing
      ? hasMorphAnchor
        ? `${flipTransform}`
        : 'translate3d(0px, 6px, 0px) scale(0.94, 0.94)'
      : flipTransform;

  const outerOpacity = isOpen ? 1 : isClosing ? 0 : hasMorphAnchor ? 0.96 : 0;
  const outerTransition = prefersReducedMotion
    ? undefined
    : phase === 'from'
      ? 'none'
      : isClosing
        ? `transform ${PICKER_EXIT_MS}ms ${PICKER_EASE}, opacity ${Math.round(PICKER_EXIT_MS * 0.85)}ms ease-out`
        : `transform 300ms ${PICKER_EASE}, opacity 210ms ease-out, box-shadow 300ms ${PICKER_EASE}`;

  const renderTelemetryBody = (tel: GeoHostTelemetry) => {
    const isStale = !tel.online || Boolean(tel.stale);
    if (isStale) {
      return (
        <div className="mt-2 pt-1.5 border-t border-[var(--hm-border)]/60 flex items-center justify-between gap-2 text-[10px] text-[var(--hm-muted)] font-mono">
          <span>{!tel.online ? '节点离线' : '遥测数据过期'}</span>
          {tel.lastSeenMs ? <span>{fmtRelativeTime(tel.lastSeenMs)}</span> : null}
        </div>
      );
    }
    const hasCpu = typeof tel.cpuPct === 'number' && Number.isFinite(tel.cpuPct);
    const hasMem = typeof tel.memPct === 'number' && Number.isFinite(tel.memPct);
    const hasBw =
      (typeof tel.txBps === 'number' && Number.isFinite(tel.txBps)) ||
      (typeof tel.rxBps === 'number' && Number.isFinite(tel.rxBps));
    const hasUp = typeof tel.uptimeSec === 'number' && Number.isFinite(tel.uptimeSec) && tel.uptimeSec > 0;
    const qPct = tel.billing ? resolveBillingPct(tel.billing) : null;
    if (!hasCpu && !hasMem && !hasBw && !hasUp && !tel.billing) return null;
    return (
      <div className="mt-2 pt-2 border-t border-[var(--hm-border)]/55 space-y-1.5 w-full tabular-nums">
        {(hasCpu || hasMem) && (
          <div className="grid grid-cols-2 gap-2.5 text-[10px]">
            <div>
              <div className="flex items-center justify-between text-[var(--hm-muted)] mb-1">
                <span>CPU</span>
                <span className="font-mono font-semibold text-[var(--hm-text)]">
                  {hasCpu ? `${tel.cpuPct!.toFixed(1)}%` : '—'}
                </span>
              </div>
              <div className="h-1.5 rounded-full bg-black/[0.07] dark:bg-white/[0.10] overflow-hidden">
                <div
                  className="h-full w-full rounded-full origin-left transition-transform duration-500 ease-out"
                  style={{
                    backgroundColor: metricBarColor(hasCpu ? tel.cpuPct! : 0, 'cpu', light),
                    transform: `scaleX(${hasCpu ? Math.max(0, Math.min(1, tel.cpuPct! / 100)) : 0})`,
                  }}
                />
              </div>
            </div>
            <div>
              <div className="flex items-center justify-between text-[var(--hm-muted)] mb-1">
                <span>RAM</span>
                <span className="font-mono font-semibold text-[var(--hm-text)]">
                  {hasMem ? `${tel.memPct!.toFixed(1)}%` : '—'}
                </span>
              </div>
              <div className="h-1.5 rounded-full bg-black/[0.07] dark:bg-white/[0.10] overflow-hidden">
                <div
                  className="h-full w-full rounded-full origin-left transition-transform duration-500 ease-out"
                  style={{
                    backgroundColor: metricBarColor(hasMem ? tel.memPct! : 0, 'mem', light),
                    transform: `scaleX(${hasMem ? Math.max(0, Math.min(1, tel.memPct! / 100)) : 0})`,
                  }}
                />
              </div>
            </div>
          </div>
        )}
        {(hasBw || hasUp) && (
          <div className="flex items-center justify-between gap-2 text-[10px] font-mono text-[var(--hm-muted)]">
            <span className="truncate">
              {hasBw ? `↑ ${fmtBps(tel.txBps)} · ↓ ${fmtBps(tel.rxBps)}` : ''}
            </span>
            {hasUp && <span className="shrink-0">Up {fmtUptime(tel.uptimeSec)}</span>}
          </div>
        )}
        {tel.billing && (
          <div className="space-y-1 pt-0.5">
            <div className="flex items-center justify-between gap-2 text-[10px] font-mono text-[var(--hm-muted)]">
              <span className="truncate">
                流量 {fmtBytes(tel.billing.billedBytes)}
                {qPct !== null && (
                  <>
                    {' / '}
                    {fmtBytes(tel.billing.quotaBytes)}{' '}
                    <span
                      className={
                        qPct >= 95
                          ? 'text-hm-error font-semibold'
                          : qPct >= 80
                            ? 'text-hm-warn font-medium'
                            : 'text-hm-accent'
                      }
                    >
                      ({qPct >= 100 ? qPct.toFixed(0) : qPct.toFixed(1)}%)
                    </span>
                  </>
                )}
              </span>
              <span className="shrink-0">95th {tel.billing.billedP95Mbps.toFixed(1)}M</span>
            </div>
            {qPct !== null && (
              <div className="h-1 rounded-full bg-black/[0.07] dark:bg-white/[0.10] overflow-hidden">
                <div
                  className={`h-full rounded-full transition-[width] duration-500 ease-out ${
                    qPct >= 95
                      ? 'bg-hm-negative'
                      : qPct >= 80
                        ? 'bg-hm-caution'
                        : 'bg-hm-positive'
                  }`}
                  style={{ width: `${Math.min(100, qPct)}%` }}
                />
              </div>
            )}
          </div>
        )}
      </div>
    );
  };

  const expandTransition = prefersReducedMotion
    ? undefined
    : isClosing
      ? `grid-template-rows ${Math.round(PICKER_EXIT_MS * 0.9)}ms ${PICKER_EASE}, opacity 120ms ease-out`
      : `grid-template-rows 280ms ${PICKER_EASE}, opacity 240ms ease-out 40ms`;

  return (
    <div
      ref={cardRef}
      role="dialog"
      aria-label={`${rendered.label} 节点详情浮窗`}
      style={{
        left: pos.left,
        ...(bottom !== undefined ? { bottom } : { top }),
        width: pos.width,
        transformOrigin,
        transform: outerTransform,
        opacity: outerOpacity,
        transition: outerTransition,
        pointerEvents: isClosing ? 'none' : 'auto',
      }}
      onPointerDown={(e) => e.stopPropagation()}
      onWheel={(e) => e.stopPropagation()}
      className={`absolute z-30 rounded-[16px] border border-slate-900/12 dark:border-white/18 bg-white/95 dark:bg-[#0f1626]/94 backdrop-blur-xl text-[var(--hm-text)] overflow-hidden will-change-transform ${
        isOpen
          ? 'shadow-[0_20px_48px_-10px_rgba(15,23,42,0.28),0_2px_6px_rgba(15,23,42,0.08)] dark:shadow-[0_24px_54px_-10px_rgba(0,0,0,0.74)]'
          : 'shadow-[0_14px_34px_-8px_rgba(15,23,42,0.20),0_1px_2px_rgba(15,23,42,0.06)] dark:shadow-[0_16px_38px_-8px_rgba(0,0,0,0.62)]'
      }`}
    >
      {/* 标题栏（与 P3 巡航/悬停卡 100% 同序同字号，展开时右侧柔和滑入关闭按钮） */}
      <div className={`${compactBox ? 'px-2.5 pt-2 pb-1.5' : 'px-3.5 pt-2.5 pb-2'} flex items-center justify-between gap-2 border-b border-[var(--hm-border)]/70`}>
        <div className="min-w-0 flex items-baseline gap-1.5">
          <span className="font-semibold text-[12.5px] tracking-[-0.015em] truncate">
            {rendered.label}
          </span>
          <span className="text-[10.5px] text-[var(--hm-muted)] tabular-nums shrink-0">
            {rendered.items.length} 个节点
          </span>
        </div>
        <div className="flex items-center gap-1.5 shrink-0">
          <span className="text-[9.5px] font-mono text-[var(--hm-muted)] whitespace-nowrap">
            {rendered.metricHint}
          </span>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭节点浮窗"
            style={{
              opacity: isOpen ? 1 : 0,
              transform: isOpen ? 'scale(1)' : 'scale(0.65)',
              transition: prefersReducedMotion ? undefined : `opacity 200ms ease-out 50ms, transform 240ms ${PICKER_EASE} 30ms`,
            }}
            className="w-5 h-5 rounded-full inline-flex items-center justify-center text-[var(--hm-muted)] hover:text-[var(--hm-text)] hover:bg-black/6 dark:hover:bg-white/10 transition-colors cursor-pointer"
          >
            <X className="w-3 h-3" />
          </button>
        </div>
      </div>

      {/* 节点统一圆角卡片列表（无论是否公开/存在主机遥测，均完整渲染操作按钮，彻底修复 PEK 无按钮问题） */}
      <div
        style={{ maxHeight: listHeight }}
        className={`${compactBox ? 'p-1.5 space-y-1.5 max-h-[126px]' : 'p-2.5 space-y-2 max-h-[328px]'} overflow-y-auto`}
      >
        {rendered.items.map((item, idx) => {
          const identity = item.sourceId || item.hostId || item.targetLineKey?.slice(4);
          const hm = lookupHostTelemetry(telemetryIdx, identity, item.name) ??
            (identity?.startsWith('pub_') ? null : item.telemetry ?? null);
          const onlineActive = hm ? hm.online && !hm.stale : true;
          const hasRtt = Boolean(item.v4 || item.v6 || item.fallback);
          const showAlertDot =
            !suppressAlerts && (isAlertState(item.worstState) || item.worstState === 'recovering');
          const canPick = Boolean(item.sourceId);
          const targetHostId = hm?.id || item.sourceId || item.hostId || '';
          const canJumpChina = Boolean(onOpenChinaNet && (hm?.hasChinaNet || item.hasChinaNet) && targetHostId);
          const canOpenDetail = Boolean(onOpenHostDetail && targetHostId && !compactBox);
          const showTargetAction = Boolean(onSelectTarget && !item.isCurrent && targetHostId !== sourcePicker.activeSourceId);
          const line = targetByKey.get(item.targetLineKey ?? item.key);
          const target = line && (!targetHostId.startsWith('pub_') || line.targetHostId === targetHostId)
            ? line : targetByKey.get(`host:${targetHostId}`);
          const isDestination = Boolean(target && routeTargetId && (target.id === routeTargetId || target.targetId === routeTargetId));
          const hasActions = canPick || canJumpChina || canOpenDetail || showTargetAction;

          const metricNode = (
            <span className="inline-flex items-center gap-1.5 shrink-0 font-mono text-[11px] tabular-nums">
              {item.v4 && (
                <span className="inline-flex items-center gap-1">
                  <span className="text-[9px] px-1 rounded-[4px] bg-slate-900/[0.06] dark:bg-white/10 text-slate-600 dark:text-slate-400 font-semibold leading-[14px]">
                    v4
                  </span>
                  <b style={{ color: item.v4.color }}>{item.v4.text}</b>
                </span>
              )}
              {item.v6 && (
                <span className="inline-flex items-center gap-1">
                  <span className="text-[9px] px-1 rounded-[4px] bg-slate-900/[0.06] dark:bg-white/10 text-slate-600 dark:text-slate-400 font-semibold leading-[14px]">
                    v6
                  </span>
                  <b style={{ color: item.v6.color }}>{item.v6.text}</b>
                </span>
              )}
              {!item.v4 && !item.v6 && (hasRtt || !hm) && (
                <b style={{ color: item.fallback?.color || '#94a3b8' }}>
                  {item.fallback?.text || '—'}
                </b>
              )}
            </span>
          );

          return (
            <div
              key={item.key}
              style={{
                transition: prefersReducedMotion
                  ? undefined
                  : `background-color 260ms ease, border-color 260ms ease`,
              }}
              className={`rounded-[12px] border ${compactBox ? 'p-2' : 'p-2.5'} ${
                item.isCurrent || isDestination
                  ? 'border-hm-accent/42 bg-hm-accent/[0.075]'
                  : isOpen
                    ? 'border-[var(--hm-border)]/75 bg-slate-900/[0.025] dark:bg-white/[0.035]'
                    : 'border-transparent bg-transparent'
              } ${hm && !onlineActive ? 'opacity-72' : ''}`}
            >
              {/* 节点主行：与 P3 保持完全一致的 [状态点][名称][健康分][源标签] ... [v4][v6] 顺序，避免名称截断与跳动 */}
              <div className="flex items-center justify-between gap-2 text-[11.5px] leading-snug">
                <span className="min-w-0 flex items-center gap-1.5">
                  <span
                    className={`size-[7px] rounded-full shrink-0 ${
                      showAlertDot
                        ? ''
                        : hm
                          ? onlineActive
                            ? 'bg-hm-positive shadow-[0_0_6px_rgba(48,209,88,0.5)]'
                            : 'bg-[#8E8E93]'
                          : canPick
                            ? 'bg-hm-accent'
                            : 'bg-[#8E8E93]/70'
                    }`}
                    style={showAlertDot ? { backgroundColor: healthStateColor(item.worstState, light) } : undefined}
                  />
                  <span className="truncate font-semibold text-[var(--hm-text)]" title={item.name}>
                    {item.name}
                  </span>
                  {hm && onlineActive && typeof hm.healthScore === 'number' && hm.healthScore > 0 && (
                    <span
                      className="text-[10.5px] font-mono font-bold tabular-nums shrink-0"
                      style={{ color: healthColor(hm.healthScore) }}
                      title="节点健康评分"
                    >
                      {hm.healthScore.toFixed(0)}
                    </span>
                  )}
                  {item.isCurrent && (
                    <span className="inline-flex items-center gap-0.5 text-[9px] px-1.5 h-[15px] rounded-full hm-primary font-semibold shrink-0">
                      <Check className="w-2.5 h-2.5" />
                      源
                    </span>
                  )}
                  {!canPick && (
                    <span
                      className="text-[9px] px-1.5 h-[15px] inline-flex items-center rounded-full bg-slate-900/[0.06] dark:bg-white/10 text-[var(--hm-muted)] shrink-0"
                      title="该节点未启用观测源探测，仅作为探测目标展示"
                    >
                      仅目标
                    </span>
                  )}
                </span>
                {metricNode}
              </div>

              {!compactBox && hm && renderTelemetryBody(hm)}

              {/* 平滑手风琴展开操作栏 */}
              {hasActions && (
                <div
                  style={{
                    display: 'grid',
                    gridTemplateRows: isOpen ? '1fr' : '0fr',
                    opacity: isOpen ? 1 : 0,
                    transition: expandTransition,
                    transitionDelay: isOpen && !prefersReducedMotion ? `${Math.min(idx * 24, 96)}ms` : '0ms',
                  }}
                >
                  <div className="overflow-hidden">
                    <div
                      style={{
                        transform: isOpen ? 'translateY(0px)' : 'translateY(-4px)',
                        transition: prefersReducedMotion ? undefined : `transform 260ms ${PICKER_EASE}`,
                      }}
                      className={`${compactBox ? 'mt-1.5 pt-1.5' : 'mt-2 pt-2'} border-t border-[var(--hm-border)]/50 flex items-center justify-between gap-2`}
                    >
                      <span className="text-[9.5px] text-[var(--hm-muted)] truncate">
                        {!hm && !compactBox ? '网络观测节点' : ''}
                      </span>
                      <div className="flex flex-wrap items-center justify-end gap-1.5 min-w-0">
                        {canOpenDetail && (
                          <button
                            type="button"
                            onClick={() => {
                              onOpenHostDetail?.(targetHostId);
                              onClose();
                            }}
                            className="inline-flex items-center gap-0.5 h-6 px-2 rounded-full text-[10px] font-medium bg-black/[0.05] dark:bg-white/[0.08] text-[var(--hm-text-secondary)] hover:bg-black/[0.09] dark:hover:bg-white/[0.14] hover:text-[var(--hm-text)] transition cursor-pointer"
                            title="查看该主机详情"
                          >
                            <span>详情</span>
                            <ArrowUpRight className="w-2.5 h-2.5" />
                          </button>
                        )}
                        {canJumpChina && !compactBox && (
                          <button
                            type="button"
                            onClick={() => {
                              onOpenChinaNet?.(targetHostId);
                              onClose();
                            }}
                            className="inline-flex items-center gap-1 h-6 px-2 rounded-full text-[10px] font-medium bg-black/[0.05] dark:bg-white/[0.08] text-[var(--hm-text-secondary)] hover:bg-hm-accent/14 hover:text-hm-accent transition cursor-pointer"
                          >
                            <Grid3X3 className="w-2.5 h-2.5" />
                            <span>四网</span>
                          </button>
                        )}
                        {item.isCurrent && onInspectSource && (
                          <button type="button" className="hm-pill-btn h-6 px-2 text-[10px]"
                            onClick={() => { onClose(); onInspectSource(); }}>
                            查看链路趋势
                          </button>
                        )}
                        {onSelectTrace && target?.traceFamilies?.length ? (
                          <button type="button" title="查看该节点的双向路由历史"
                            className="hm-mtr-tag"
                            onClick={() => { onClose(); onSelectTrace(target); }}>MTR</button>
                        ) : null}
                        {showTargetAction && (
                          <button
                            type="button"
                            disabled={!target || isDestination}
                            title={isDestination ? '当前观测目标' : target ? '查看当前观测源到此节点的链路' : '当前观测源及筛选条件下暂无此节点的探测线路'}
                            className="inline-flex items-center h-6 px-2 rounded-full text-[10px] font-medium text-hm-accent bg-hm-accent/10 disabled:opacity-45"
                            onClick={() => {
                              if (target) onSelectTarget?.(target);
                              onClose();
                            }}
                          >
                            {isDestination ? '当前目标' : '设为观测目标'}
                          </button>
                        )}
                        {canPick && (
                          <button
                            type="button"
                            onClick={() => onSelectSourceItem(item)}
                            className={`inline-flex items-center gap-1 h-6 px-2.5 rounded-full text-[10px] font-medium transition cursor-pointer ${
                              item.isCurrent
                                ? 'bg-hm-accent/15 text-hm-accent hover:bg-hm-accent/22'
                                : 'hm-primary'
                            }`}
                          >
                            {item.isCurrent ? '聚焦视角' : '设为观测源'}
                          </button>
                        )}
                      </div>
                    </div>
                  </div>
                </div>
              )}
            </div>
          );
        })}
      </div>

      {/* 底部状态提示栏（同步手风琴展开） */}
      <div
        style={{
          display: 'grid',
          gridTemplateRows: isOpen ? '1fr' : '0fr',
          opacity: isOpen ? 1 : 0,
          transition: expandTransition,
        }}
      >
        <div className="overflow-hidden">
          <div className="px-3.5 py-1.5 border-t border-[var(--hm-border)]/60 bg-slate-900/[0.025] dark:bg-white/[0.03] text-[9.5px] text-[var(--hm-muted)] flex items-center justify-between gap-2">
            <span>
              {compactBox
                ? hasSelectable
                  ? '点击设为观测源'
                  : '暂无可选观测源'
                : '点击地图空白处关闭'}
            </span>
            {!compactBox && <span className="font-mono opacity-75">ESC 关闭</span>}
          </div>
        </div>
      </div>
    </div>
  );
});
AnimatedCityPickerOverlay.displayName = 'AnimatedCityPickerOverlay';

const WorldGeoMapInner: React.FC<WorldGeoMapProps> = ({
  source,
  targets,
  backbone,
  focusRegion = 'GLOBAL',
  regionFocusRequest = 0, topology,
  metricLabel = 'P50',
  height = 'var(--hm-globe-stage-height, 65dvh)',
  interactive,
  allowFullscreen,
  fullscreenTitle,
  selectedTargetId,
  routeTargetId,
  onInspectSource, detailPanelOpen, targetSourceId, onSelectTrace,
  onSelectTarget,
  sourcePicker,
  onFocusedClusterChange,
  autoTour,
  onPreviewModeChange,
  lockSourceNonce,
  onUnlockSource,
  loading = false,
  loadingLabel,
  compact,
  fitOverview = false,
  viewportInsetRight = 0,
  viewportInsetTop = 0, controlsTopOffset,
  boundRegion = false,
  hostTelemetry,
  onOpenChinaNet,
  onOpenHostDetail,
  onMiniNodeClick,
  externalFocusCity,
  suppressAlerts = false,
  previewBadgeLabel = '全球骨干',
}) => {
  const globeWindow = useGlobeWindow();
  const globeView = React.useContext(GlobeViewContext);
  const isCompact = compact ?? (typeof height === 'number' && height < 220);
  // 小地图强制隐藏主机遥测（使用紧凑简版悬停浮窗，避免在 16:10 小框内撑爆裁切）
  const telemetryIdx = useMemo(
    () => (isCompact ? null : buildHostTelemetryIndex(hostTelemetry)),
    [hostTelemetry, isCompact]
  );
  const inlineWrapRef = useRef<HTMLDivElement | null>(null);
  const [externalFlight, setExternalFlight] = useState<{
    key: string;
    lon: number;
    lat: number;
    zoom?: number;
    ripple?: boolean;
  } | null>(null);
  const lastExtFocusNonceRef = useRef<number>(0);
  const skipNextResetClearRef = useRef<boolean>(false);
  const isMobile = useIsMobile();
  const isCoarse = useCoarsePointer();
  const isTouchEnv = isMobile || isCoarse;
  const [fsOpen, setFsOpen] = useState(false);
  const [inlinePicker, setInlinePicker] = useState<PinnedCityPicker | null>(null);
  const [inlinePickerExiting, setInlinePickerExiting] = useState(false);
  const [fsPicker, setFsPicker] = useState<PinnedCityPicker | null>(null);
  const [fsPickerExiting, setFsPickerExiting] = useState(false);
  const [focusedInlineIata, setFocusedInlineIata] = useState<string>('');
  const pickerSeqRef = useRef<number>(0);

  // 手动切源视角锁定状态（支持外部 lockSourceNonce 与地球选源浮窗 100% 统一）
  const isValidCoord = (lat?: number, lon?: number) => hasGlobeCoordinates({ lat, lon });
  const pickActiveSourceCoord = (
    picker?: WorldGeoSourcePickerConfig
  ): { id: string; lat: number; lon: number } | null => {
    const activeId = picker?.activeSourceId;
    if (!activeId || !picker?.availableSources?.length) return null;
    const opt = picker.availableSources.find((o) => o.id === activeId);
    if (opt && isValidCoord(opt.lat, opt.lon)) {
      return { id: opt.id, lat: opt.lat!, lon: opt.lon! };
    }
    return null;
  };
  const sourcePickerRef = useRef(sourcePicker);
  sourcePickerRef.current = sourcePicker;

  const initLocked = Boolean(typeof lockSourceNonce === 'number' && lockSourceNonce > 0);
  const [localLocked, setSourceLocked] = useState<boolean>(initLocked);
  const sourceLocked = topology ? topology === 'source' : localLocked;
  const [lockEpoch, setLockEpoch] = useState<number>(initLocked ? 1 : 0);
  const [pickedTarget, setPickedTarget] = useState<{ id: string; lat?: number; lon?: number } | null>(() =>
    initLocked ? pickActiveSourceCoord(sourcePicker) : null
  );
  const lastLockNonceRef = useRef<number>(typeof lockSourceNonce === 'number' ? lockSourceNonce : 0);
  const lastInternalPickAtRef = useRef<number>(0);
  const lastLockCoordRef = useRef<{ epoch: number; region: string; srcKey: string; lat: number; lon: number; rev: number } | null>(null);

  const light = !useIsDarkTheme();

  // 主地图接收单指旋转和双指缩放，非交互预览仍可交给页面滚动。
  const insetRegion = boundRegion && focusRegion !== 'GLOBAL' ? focusRegion : undefined;
  const inlineInteractive = (interactive ?? true) && (!isCompact || Boolean(insetRegion) || !isTouchEnv);
  const isLargeGlobe = !isCompact && (typeof height === 'string' || height >= 260);
  const showFullscreenBtn = allowFullscreen ?? (isTouchEnv || isLargeGlobe);
  // 大的全球地球默认开启自动缓慢自转与地区轮番展开（无源全球骨干预览）；
  // 选择观测源或目标后锁定单源，区域定位保持当前图。
  const baseAutoTour =
    (autoTour ?? (!isCompact && isLargeGlobe)) &&
    focusRegion === 'GLOBAL' &&
    (sourcePicker ? true : !selectedTargetId);
  // Keep the paused graph on screen so a pointer-down does not replace the node being clicked.
  const [pausedScene, setPausedScene] = useState<'backbone' | 'standard' | null>(null);
  const effectiveAutoTour = baseAutoTour && !sourceLocked && pausedScene === null;

  const prefersReducedMotion =
    typeof window !== 'undefined' &&
    Boolean(window.matchMedia?.('(prefers-reduced-motion: reduce)').matches);

  const [inlinePreviewActive, setInlinePreviewActive] = useState<boolean>(
    () => Boolean(effectiveAutoTour && !prefersReducedMotion)
  );
  const [fsPreviewActive, setFsPreviewActive] = useState<boolean>(
    () => Boolean(effectiveAutoTour && !prefersReducedMotion)
  );

  const lastRegionRequest = useRef(regionFocusRequest);
  useEffect(() => {
    if (focusRegion !== 'GLOBAL' || lastRegionRequest.current !== regionFocusRequest) {
      setSourceLocked(false);
      setPickedTarget(null);
      setPausedScene(null);
    }
    lastRegionRequest.current = regionFocusRequest;
  }, [focusRegion, regionFocusRequest]);

  // 响应父组件递增 lockSourceNonce（下拉菜单 / 按钮 / 浮窗回调统一触发）
  useEffect(() => {
    const nextNonce = typeof lockSourceNonce === 'number' ? lockSourceNonce : 0;
    if (nextNonce === lastLockNonceRef.current) return;
    lastLockNonceRef.current = nextNonce;
    if (nextNonce === 0) {
      setSourceLocked(false);
      setPickedTarget(null);
      setPausedScene(null);
      lastLockCoordRef.current = null;
    } else {
      setSourceLocked(true);
      setInlinePreviewActive(false);
      setFsPreviewActive(false);
      // 若刚刚由内部选源浮窗触发过置锁（同一用户点击导致父级同步递增 nonce），避免重复递增 epoch 造成二次起飞
      const now = Date.now();
      if (now - lastInternalPickAtRef.current > 150) {
        // 同步从 availableSources 取目标源坐标写入 pickedTarget，避免骨架期回飞东亚或先飞旧源坐标
        setPickedTarget(pickActiveSourceCoord(sourcePickerRef.current));
        setLockEpoch((e) => e + 1);
      }
    }
  }, [lockSourceNonce]);

  const coordsCloseEnough = (
    a: { lat?: number; lon?: number } | null | undefined,
    b: { lat?: number; lon?: number } | null | undefined
  ): boolean => {
    if (!a || !b || !isValidCoord(a.lat, a.lon) || !isValidCoord(b.lat, b.lon)) return false;
    return greatCircleAngle({ lon: a.lon!, lat: a.lat! }, { lon: b.lon!, lat: b.lat! }) * (180 / Math.PI) < 0.05;
  };

  // 仅当父级 source 的 id 相同且坐标球面角距 < 0.05° 时才清除 pickedTarget（防旧坐标误清与簇坐标二次微飞）
  useEffect(() => {
    if (
      pickedTarget &&
      source?.id &&
      source.id === pickedTarget.id &&
      coordsCloseEnough(source, pickedTarget)
    ) {
      setPickedTarget(null);
    }
  }, [pickedTarget, source?.id, source?.lat, source?.lon]);

  const handleResumeAutoRotate = useCallback(() => {
    setPausedScene(null);
    setSourceLocked(false);
    setPickedTarget(null);
    lastLockCoordRef.current = null;
    if (baseAutoTour && !prefersReducedMotion) {
      setInlinePreviewActive(true);
      setFsPreviewActive(true);
    }
    onUnlockSource?.();
  }, [baseAutoTour, prefersReducedMotion, onUnlockSource]);

  const routeEnd = useMemo(() => {
    if (!routeTargetId) return undefined;
    // The map draws one arc to the representative coordinate of each city cluster.
    return targets.find(cluster => (cluster.clusterTargets ?? [cluster]).some(point =>
      point.id === routeTargetId || point.targetId === routeTargetId ||
      (point.iata && `iata:${point.iata}` === routeTargetId)));
  }, [routeTargetId, targets]);

  const cameraLock = useMemo<GlobeCameraLock | null>(() => {
    if (!sourceLocked || focusRegion !== 'GLOBAL' ||
      (!topology && lastRegionRequest.current !== regionFocusRequest)) return null;
    let srcLon = source?.lon;
    let srcLat = source?.lat;
    let srcKey = source?.id || source?.name || '';
    const hasPickedCoord = Boolean(pickedTarget && isValidCoord(pickedTarget.lat, pickedTarget.lon));
    const sourceSyncedToPicked = Boolean(
      pickedTarget &&
        source?.id &&
        source.id === pickedTarget.id &&
        coordsCloseEnough(source, pickedTarget)
    );
    if (hasPickedCoord && !sourceSyncedToPicked && pickedTarget) {
      srcLon = pickedTarget.lon;
      srcLat = pickedTarget.lat;
      srcKey = pickedTarget.id;
    }
    if (!isValidCoord(srcLat, srcLon)) {
      return null;
    }
    const finalLat = srcLat!;
    const finalLon = srcLon!;
    const prevCoord = lastLockCoordRef.current;
    let coordRev = 0;
    if (
      prevCoord &&
      prevCoord.epoch === lockEpoch &&
      prevCoord.region === focusRegion &&
      prevCoord.srcKey === srcKey
    ) {
      const movedDeg =
        greatCircleAngle({ lon: prevCoord.lon, lat: prevCoord.lat }, { lon: finalLon, lat: finalLat }) *
        (180 / Math.PI);
      if (movedDeg >= 0.05) {
        coordRev = prevCoord.rev + 1;
        lastLockCoordRef.current = {
          epoch: lockEpoch,
          region: focusRegion,
          srcKey,
          lat: finalLat,
          lon: finalLon,
          rev: coordRev,
        };
      } else {
        coordRev = prevCoord.rev;
      }
    } else {
      lastLockCoordRef.current = {
        epoch: lockEpoch,
        region: focusRegion,
        srcKey,
        lat: finalLat,
        lon: finalLon,
        rev: 0,
      };
    }
    const zoom = topology ? 1 : isMobile || isCompact ? CAMERA_LOCK_DEFAULT_ZOOM_COMPACT : CAMERA_LOCK_DEFAULT_ZOOM_DESKTOP;
    const destination = routeEnd && isValidCoord(routeEnd.lat, routeEnd.lon) && (!pickedTarget || sourceSyncedToPicked)
      ? { lat: routeEnd.lat, lon: routeEnd.lon } : undefined;
    return {
      destination,
      key: `src-lock|${focusRegion}|${srcKey}|${lockEpoch}|${coordRev}|${destination?.lat ?? ''}|${destination?.lon ?? ''}`,
      lon: finalLon,
      lat: finalLat,
      zoom,
    };
  }, [
    sourceLocked, regionFocusRequest, topology,
    routeEnd?.lat,
    routeEnd?.lon,
    source?.id,
    source?.name,
    source?.lat,
    source?.lon,
    pickedTarget,
    focusRegion,
    isMobile,
    isCompact,
    lockEpoch,
  ]);

  useEffect(() => {
    if (!effectiveAutoTour) {
      setInlinePreviewActive(false);
      setFsPreviewActive(false);
    }
  }, [effectiveAutoTour]);

  useEffect(() => {
    if (fsOpen) {
      setFsPreviewActive(Boolean(effectiveAutoTour && !prefersReducedMotion));
    }
  }, [fsOpen, effectiveAutoTour, prefersReducedMotion]);

  // 大区定位只移动镜头，保留点选前的拓扑，避免仅存在于巡展的节点在放大时消失。
  const isInlineBackbone = topology ? topology === 'backbone' : focusRegion !== 'GLOBAL' ? Boolean(globeView?.view?.backbone)
    : Boolean(baseAutoTour && !sourceLocked && (pausedScene ? pausedScene === 'backbone' : inlinePreviewActive));
  const isFsBackbone = Boolean(baseAutoTour && !sourceLocked && (pausedScene ? pausedScene === 'backbone' : fsPreviewActive));

  const pauseInline = useCallback(() => setPausedScene(isInlineBackbone ? 'backbone' : 'standard'), [isInlineBackbone]);
  const pauseFullscreen = useCallback(() => setPausedScene(isFsBackbone ? 'backbone' : 'standard'), [isFsBackbone]);

  useEffect(() => {
    onPreviewModeChange?.(isInlineBackbone);
  }, [isInlineBackbone, onPreviewModeChange]);

  const regionTitle = isGlobeContinentRegion(focusRegion)
    ? GLOBE_REGION_META_MAP[focusRegion].globeTitle
    : isFsBackbone
      ? '全球骨干网络 3D 拓扑'
      : '全球 3D 网络拓扑地球';

  const validTargets = useMemo(() => targets.filter(hasGlobeCoordinates), [targets]);
  const hasChinaPoints = validTargets.some(t => t.hasChinaISP);

  const targetByKey = useMemo(() => {
    const byKey = new Map<string, GeoNodePoint>();
    for (const cluster of targets) {
      for (const point of cluster.clusterTargets ?? [cluster]) {
        byKey.set(`tgt:${point.id}`, point);
        if (point.targetHostId && !byKey.has(`host:${point.targetHostId}`)) byKey.set(`host:${point.targetHostId}`, point);
      }
    }
    return byKey;
  }, [targets]);

  const hasAnyTargetIncidentTime = useMemo(
    () =>
      validTargets.some((t) => {
        const subs = Array.isArray(t.clusterTargets) && t.clusterTargets.length > 0 ? t.clusterTargets : [t];
        return subs.some((s) => s.health?.started_at_ms != null && isAlertState(effectiveAlertState(s.health)));
      }),
    [validTargets]
  );
  const nowTickMs = useNowTick(30000, hasAnyTargetIncidentTime);
  const effectiveNowMs = hasAnyTargetIncidentTime ? nowTickMs : 0;

  const targetTipMode: false | 'mini' | 'mobile' = isCompact
    ? 'mini'
    : isMobile && !fsOpen
      ? 'mobile'
      : false;
  const compactBackboneTip = isCompact || (isMobile && !fsOpen);

  // 标准交互态图（含紫色 SRC 源节点 + SRC → 各目标延迟）
  const standardGraph = useMemo<GlobeGraphBundle>(() => {
    const hasSource = Boolean(source && hasGlobeCoordinates(source));

    const isNodeSelected = (pt: GeoNodePoint): boolean =>
      Boolean(
        selectedTargetId &&
          (selectedTargetId === pt.id ||
            (pt.targetId && selectedTargetId === pt.targetId) ||
            (pt.iata && selectedTargetId === `iata:${pt.iata}`))
      );

    const nextArcs: GlobeArcItem[] = [];
    const nextNodes: GlobeNodeItem[] = [];
    const usedIds = new Map<string, number>();

    for (const t of validTargets) {
      const rawSubs = Array.isArray(t.clusterTargets) && t.clusterTargets.length >= 1 ? t.clusterTargets : [t];
      const physicalCount = dedupePhysicalGeoTargets(rawSubs).length;
      // 城市保留聚合告警环。选中线的颜色、流态、悬停和点击只使用这一条测量。
      const selected = selectedTargetId ? rawSubs.find(isNodeSelected) : undefined;
      const isSel = Boolean(selected);
      const line = selected ?? t;
      const val = line.metricMs ?? line.p50Ms ?? line.meanMs ?? line.p95Ms;
      const worstSub = pickWorstTargetSub(rawSubs);
      const flowSub = selected ?? pickFlowTargetSub(rawSubs);
      const flow = buildGlobeArcFlow(flowSub.live, flowSub.health);
      const worstState = suppressAlerts ? 'healthy' : effectiveAlertState(worstSub.health);
      const lineState = selected && !suppressAlerts ? effectiveAlertState(selected.health) : worstState;
      const isOutage = !suppressAlerts && (lineState === 'outage' || flow?.state === 'outage');
      const isCrit = !suppressAlerts && isCriticalOrOutage(worstState);
      const suppressLine = suppressAlerts || (selected ? Boolean(selected.health?.suppressed)
        : !isAlertState(worstState) && rawSubs.some(s => s.health?.suppressed));
      const col = latencyColor(val, line.lossPct, line.status, suppressLine);
      const arcCol = isOutage ? (light ? '#8E8E93' : '#98989D') : col;
      const statusRingColor =
        !suppressAlerts && isSevereState(worstState)
          ? healthStateColor(worstState, light)
          : undefined;
      const tooltipHtml = buildTargetTooltipHtml(
        t,
        metricLabel,
        light,
        effectiveNowMs,
        telemetryIdx,
        suppressAlerts,
        targetTipMode
      );
      const arcId = `arc:${line.id}`;

      // 与骨干预览态对齐地区节点 ID，鼠标悬停切换视图时 Tooltip 无缝刷新不闪烁
      const baseId = `node:${makeRegionKey(t.iata, t.lat, t.lon)}`;
      const seen = usedIds.get(baseId) ?? 0;
      usedIds.set(baseId, seen + 1);
      const nodeId = seen === 0 ? baseId : `${baseId}#${seen}`;

      if (hasSource && source) {
        const sameSpot = Math.abs(source.lat - t.lat) < 0.08 && Math.abs(source.lon - t.lon) < 0.08;
        if (!sameSpot) {
          nextArcs.push({
            id: arcId, continuous: true,
            from: { lon: source.lon, lat: source.lat },
            to: { lon: t.lon, lat: t.lat },
            color: arcCol,
            width: isSel ? 3 : isCompact ? 1.35 : 1.75,
            opacity: selectedTargetId
              ? isSel
                ? 1
                : light
                  ? 0.28
                  : 0.24
              : light
                ? 0.9
                : 0.86,
            highlighted: isSel || isCrit,
            animated: !isCompact,
            trail: Boolean(flow) && !isCompact,
            flow: flow
              ? suppressAlerts
                ? { ...flow, state: 'healthy', suppressAlertVisual: true }
                : flow
              : undefined,
            tooltipHtml: selected && selected !== t
              ? buildTargetTooltipHtml(selected, metricLabel, light, effectiveNowMs, telemetryIdx, suppressAlerts, targetTipMode)
              : tooltipHtml,
            data: line,
          });
        }
      }

      const showTrace = selected ? Boolean(selected.traceFamilies?.length) : rawSubs.some(s => s.traceFamilies?.length);
      nextNodes.push({
        id: nodeId,
        arcId,
        lon: t.lon,
        lat: t.lat,
        label: t.iata || line.name,
        hasMTR: showTrace,
        labelTone: 'default',
        color: col,
        size: isSel ? (isCompact ? 5 : 6.2) : isCompact ? 3.8 : 4.6,
        pulse: isCrit && !isCompact,
        pulseHz: isCrit ? 0.5 : undefined,
        statusRingColor,
        highlighted: isSel || isCrit,
        priority: (isSel ? 40 : 0) + (isCrit ? 18 : 0) + (physicalCount >= 2 ? 10 : 0),
        tooltipHtml,
        data: t,
      });
    }

    if (hasSource && source) {
      const srcIata = String(source.iata || '').trim().toUpperCase();
      const srcHm = lookupHostTelemetry(telemetryIdx, source.id, source.name);
      const srcDot = srcHm
        ? `<span style="width:6px;height:6px;border-radius:99px;background:${
            srcHm.online && !srcHm.stale ? (light ? '#34C759' : '#30D158') : '#8E8E93'
          };display:inline-block;flex-shrink:0${
            srcHm.online && !srcHm.stale ? ';box-shadow:0 0 6px rgba(48,209,88,0.55)' : ''
          }"></span>`
        : '';
      const srcScore =
        srcHm && srcHm.online && !srcHm.stale && typeof srcHm.healthScore === 'number' && srcHm.healthScore > 0
          ? `<span style="font-size:11px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-weight:700;color:${healthColor(srcHm.healthScore)}">${srcHm.healthScore.toFixed(0)}</span>`
          : '';
      const srcTelHtml = !compactBackboneTip && srcHm ? buildHostTelemetryMiniHtml(srcHm, light, false) : '';
      nextNodes.push({
        id: 'node:src',
        lon: source.lon,
        lat: source.lat,
        label: srcIata || 'SRC',
        labelTone: 'source',
        labelPosition: 'top',
        color: light ? '#7c3aed' : '#a855f7',
        size: isCompact ? 5 : 6.4,
        pulse: !isCompact,
        highlighted: true,
        priority: 90,
        tooltipHtml: `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;font-weight:600;font-size:12px;margin-bottom:3px"><span style="color:${light ? '#6d28d9' : '#c084fc'}">${escapeHtml(srcIata ? `${srcIata} · 当前观测源` : '当前观测源')}</span>${srcScore}</div><div style="display:flex;align-items:center;gap:5.5px;font-size:11.5px;font-weight:${srcHm ? '600' : '400'};line-height:1.35">${srcDot}<span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${escapeHtml(source.name)}</span></div>${srcTelHtml}`,
        data: {
          id: `src:${source.id || source.name}`,
          targetHostId: source.id,
          name: source.name,
          iata: srcIata || undefined,
          lat: source.lat,
          lon: source.lon,
          p95Ms: 0,
          lossPct: 0,
        } as GeoNodePoint,
      });
    }

    const cam = computeInitialGlobeCamera(
      focusRegion,
      hasSource ? source : undefined,
      validTargets.map((t) => ({ lon: t.lon, lat: t.lat }))
    );
    return { arcs: nextArcs, nodes: nextNodes, cameraTarget: cam };
  }, [source, validTargets, focusRegion, metricLabel, light, selectedTargetId, isCompact, effectiveNowMs, telemetryIdx, suppressAlerts, targetTipMode, compactBackboneTip]);

  const resolvedBackbone = useMemo<BackboneTopologyData | null>(() => {
    const base =
      backbone && Array.isArray(backbone.nodes) && backbone.nodes.length >= 2
        ? backbone
        : buildFallbackBackbone(source, validTargets);
    if (!telemetryIdx || telemetryIdx.list.length === 0) return base;
    // 将有经纬度但尚未出现在骨干拓扑中的公开主机节点补入，确保全球网络地球不遗漏任何公开节点
    const nodes: BackboneNodeData[] = base ? base.nodes.slice() : [];
    const seenIds = new Set(nodes.map((n) => String(n.id || '').replace(/^peer:/, '').trim()));
    const seenNames = new Set(nodes.map((n) => String(n.name || '').trim().toLowerCase()));
    for (const h of telemetryIdx.list) {
      if (typeof h.lat !== 'number' || typeof h.lon !== 'number' || !Number.isFinite(h.lat) || !Number.isFinite(h.lon) || (h.lat === 0 && h.lon === 0)) {
        continue;
      }
      const normName = String(h.alias || '').trim().toLowerCase();
      if (h.id ? seenIds.has(h.id) : seenNames.has(normName)) continue;
      if (h.id) seenIds.add(h.id);
      if (normName) seenNames.add(normName);
      nodes.push({
        id: h.id,
        name: h.alias,
        iata: h.iata,
        region: h.region,
        lat: h.lat,
        lon: h.lon,
        peer_count: 0,
        avg_loss_pct: 0,
      });
    }
    if (nodes.length === 0) return null;
    return { nodes, edges: base ? base.edges : [] };
  }, [backbone, source, validTargets, telemetryIdx]);

  // 自动预览态图（无源全球骨干 Mesh + 每节点到其他 peer 平均延迟）
  const backboneGraph = useMemo<GlobeGraphBundle | null>(() => {
    if (!resolvedBackbone) return null;
    return buildBackboneGraph(
      resolvedBackbone,
      validTargets,
      metricLabel,
      light,
      isCompact,
      telemetryIdx,
      suppressAlerts,
      compactBackboneTip
    );
  }, [resolvedBackbone, validTargets, metricLabel, light, isCompact, telemetryIdx, suppressAlerts, compactBackboneTip]);

  // 骨干拓扑只包含主机。复用观测图的点、连线及点击数据，同城已有节点时由城市浮窗列出四网目标。
  const previewGraph = useMemo(() => {
    if (!backboneGraph || !hasChinaPoints) return backboneGraph;
    const extra = standardGraph.nodes.filter(node =>
      (node.data as GeoNodePoint | undefined)?.hasChinaISP && !backboneGraph.clusterByNodeId?.has(node.id));
    if (!extra.length) return backboneGraph;
    const arcIds = new Set(extra.map(node => node.arcId));
    return {
      ...backboneGraph,
      nodes: [...backboneGraph.nodes, ...extra],
      arcs: [...backboneGraph.arcs, ...standardGraph.arcs.filter(arc => arcIds.has(arc.id))],
    };
  }, [backboneGraph, standardGraph, hasChinaPoints]);

  const inlineGraph = isInlineBackbone && previewGraph ? previewGraph : standardGraph;
  const fsGraph = isFsBackbone && previewGraph ? previewGraph : standardGraph;
  useLayoutEffect(() => {
    if (!globeView || (loading && !inlineGraph.nodes.length)) return;
    const backbone = inlineGraph === previewGraph;
    const regions = getGlobeFocusRegions(inlineGraph.nodes.map(node => {
      const point = inlineGraph.clusterByNodeId?.get(node.id)?.nodes[0] ?? node.data as GeoNodePoint | undefined;
      return { iata: point?.iata, name: point?.name, region: point?.region, lat: node.lat, lon: node.lon };
    }));
    if (globeView.view?.backbone !== backbone || globeView.view.regions.join() !== regions.join()) {
      globeView.setView({ backbone, regions });
    }
  }, [globeView, inlineGraph, previewGraph, loading]);

  // resetKey 严禁包含 previewActive，防止退出预览瞬间意外重置回自动预览或弹跳视角
  const resetKey = `${focusRegion}|${regionFocusRequest}|${source?.name || ''}|${source?.lat?.toFixed(2) || ''},${source?.lon?.toFixed(2) || ''}`;

  // 游客浮窗不能继续使用撤回的主机信息或改指其他对端的旧任务。普通采样刷新不关闭浮窗。
  const publicDirectory = useMemo(() => {
    if ((!inlinePicker && !fsPicker) || !sourcePicker?.activeSourceId?.startsWith('pub_')) return '';
    return JSON.stringify([
      sourcePicker.availableSources.map(h => [h.id, h.name, h.hasChinaNet]).sort(),
      telemetryIdx?.list.map(h => [h.id, h.alias, h.hasChinaNet]).sort(),
      resolvedBackbone?.nodes.map(n => [n.id, n.name]).sort(),
      targets.flatMap(city => (city.clusterTargets ?? [city]).map(t => [t.id, t.targetHostId, t.name])).sort(),
    ]);
  }, [inlinePicker, fsPicker, sourcePicker, telemetryIdx, resolvedBackbone, targets]);
  const previousDirectory = useRef('');
  useLayoutEffect(() => {
    if (previousDirectory.current && previousDirectory.current !== publicDirectory) {
      setInlinePicker(null);
      setFsPicker(null);
    }
    previousDirectory.current = publicDirectory;
  }, [publicDirectory]);

  // 切换区域、全屏或按 ESC 时自动关闭固定选源浮窗（小地图联动切回 GLOBAL 时跳过本次清理以免误关刚展开的浮窗）
  useEffect(() => {
    if (skipNextResetClearRef.current) {
      skipNextResetClearRef.current = false;
      return;
    }
    setInlinePicker(null);
    setFsPicker(null);
  }, [focusRegion, sourcePicker?.activeSourceId, hasChinaPoints, topology, routeTargetId]);

  useEffect(() => {
    if (!fsOpen) setFsPicker(null);
  }, [fsOpen]);

  useOverlayStackEntry({
    open: Boolean(inlinePicker || fsPicker),
    onClose: () => { setInlinePicker(null); setFsPicker(null); },
  });

  const buildCityPicker = useCallback(
    (
      node: GlobeNodeItem,
      screenPos: GlobeSelectScreenPos | undefined,
      isBackboneMode: boolean
    ): PinnedCityPicker | null => {
      if (!sourcePicker) return null;
      const bbCluster = backboneGraph?.clusterByNodeId?.get(node.id);
      const geoPt = node.data as GeoNodePoint | undefined;
      const iata = String(
        bbCluster?.iata ||
          geoPt?.iata ||
          (node.id === 'node:src' ? source?.iata : '') ||
          ''
      )
        .trim()
        .toUpperCase();
      const lat = bbCluster?.lat ?? geoPt?.lat ?? node.lat;
      const lon = bbCluster?.lon ?? geoPt?.lon ?? node.lon;
      const label = iata || bbCluster?.label || geoPt?.name || node.label || '节点';

      const sameCity = (cIata?: string, cLat?: number, cLon?: number) => {
        const up = String(cIata || '').trim().toUpperCase();
        if (iata && up) return up === iata;
        if (
          typeof cLat === 'number' &&
          typeof cLon === 'number' &&
          Number.isFinite(cLat) &&
          Number.isFinite(cLon) &&
          (cLat !== 0 || cLon !== 0)
        ) {
          return Math.abs(cLat - lat) < 0.25 && Math.abs(cLon - lon) < 0.25;
        }
        return false;
      };

      const rows: PickerNodeRow[] = [];
      const seenSourceIds = new Set<string>();
      const seenNames = new Set<string>();
      const activeId = sourcePicker.activeSourceId || '';

      // 1. 优先汇总该城市骨干节点（同时带完整 Peer 均 v4/v6 延迟）
      const bbNodes = (resolvedBackbone?.nodes || [])
        .filter((n) => sameCity(n.iata, n.lat, n.lon))
        .slice()
        .sort((a, b) => {
          const ma = pickBackboneNodeMs(a, metricLabel, 'all') || 99999;
          const mb = pickBackboneNodeMs(b, metricLabel, 'all') || 99999;
          if (Math.abs(ma - mb) > 0.05) return ma - mb;
          return a.name.localeCompare(b.name);
        });

      const metricHint = isBackboneMode ? `Peer 均 ${metricLabel}` : `当前源 ${metricLabel}`;

      const suppressedBbNodeIds = new Set<string>();
      for (const e of resolvedBackbone?.edges || []) {
        if (isBackboneEdgeSuppressed(e)) {
          suppressedBbNodeIds.add(e.from_id);
          suppressedBbNodeIds.add(e.to_id);
        }
      }

      for (const n of bbNodes) {
        const opt = matchSourceOption(sourcePicker.availableSources, n.id, n.name);
        const sid = opt?.id || null;
        const normName = (opt?.name || n.name).trim().toLowerCase();
        const rowId = sid || String(n.id || '').replace(/^peer:/, '').trim();
        if (rowId ? seenSourceIds.has(rowId) : seenNames.has(normName)) continue;
        if (rowId) seenSourceIds.add(rowId);
        seenNames.add(normName);

        const loss = Number(n.avg_loss_pct ?? 0);
        const v4Val = pickBackboneNodeMs(n, metricLabel, 'v4');
        const v6Val = pickBackboneNodeMs(n, metricLabel, 'v6');
        const allVal = pickBackboneNodeMs(n, metricLabel, 'all');
        const rowWorst = suppressAlerts
          ? ('healthy' as LinkHealthState)
          : pickWorstHealthState([opt?.worst_state, resolveBackboneNodeState(n)]);
        const rowSuppress =
          suppressAlerts ||
          (!isAlertState(rowWorst) &&
            Boolean(n.suppressed || n.health?.suppressed || suppressedBbNodeIds.has(n.id)));
        const v4 = isBackboneMode && v4Val > 0 ? fmtRawCompactMsValue(v4Val, loss, '', rowSuppress) : null;
        const v6 = isBackboneMode && v6Val > 0 ? fmtRawCompactMsValue(v6Val, loss, '', rowSuppress) : null;
        const fallback = isBackboneMode && !v4 && !v6 && allVal > 0 ? fmtRawCompactMsValue(allVal, loss, '', rowSuppress) : null;
        const tel = lookupHostTelemetry(telemetryIdx, sid || n.id, opt?.name || n.name);

        rows.push({
          key: sid ? `src:${sid}` : `bb:${n.id}`,
          name: opt?.name || n.name,
          sourceId: sid,
          hostId: tel?.id || sid || String(n.id || '').replace(/^peer:/, '').trim() || undefined,
          lat: opt?.lat ?? n.lat,
          lon: opt?.lon ?? n.lon,
          worstState: rowWorst,
          isCurrent: Boolean(sid && sid === activeId),
          hasChinaNet: Boolean(tel?.hasChinaNet || opt?.hasChinaNet),
          v4,
          v6,
          fallback,
          telemetry: tel,
        });
      }

      // 2. 补充该城市下暂无骨干样本但可作为观测源的节点
      for (const opt of sourcePicker.availableSources) {
        if (seenSourceIds.has(opt.id)) continue;
        if (!sameCity(opt.iata, opt.lat, opt.lon)) continue;
        seenSourceIds.add(opt.id);
        seenNames.add(opt.name.trim().toLowerCase());
        const tel = lookupHostTelemetry(telemetryIdx, opt.id, opt.name);
        rows.push({
          key: `src:${opt.id}`,
          name: opt.name,
          sourceId: opt.id,
          hostId: tel?.id || opt.id,
          lat: opt.lat,
          lon: opt.lon,
          worstState: suppressAlerts ? 'healthy' : opt.worst_state,
          isCurrent: opt.id === activeId,
          hasChinaNet: Boolean(tel?.hasChinaNet || opt.hasChinaNet),
          v4: null,
          v6: null,
          fallback: null,
          telemetry: tel,
        });
      }

      // 2b. 补充该城市下仅公开主机状态但未加入全球网络探测的节点
      if (telemetryIdx) {
        for (const hm of telemetryIdx.list) {
          const normName = String(hm.alias || '').trim().toLowerCase();
          if (hm.id ? seenSourceIds.has(hm.id) : seenNames.has(normName)) continue;
          if (!sameCity(hm.iata, hm.lat, hm.lon)) continue;
          if (hm.id) seenSourceIds.add(hm.id);
          if (normName) seenNames.add(normName);
          rows.push({
            key: `host:${hm.id}`,
            name: hm.alias,
            sourceId: null,
            hostId: hm.id,
            lat: hm.lat,
            lon: hm.lon,
            isCurrent: false,
            v4: null,
            v6: null,
            fallback: null,
            telemetry: hm,
          });
        }
      }

      // Include measured destinations even when another host in the city is already listed as a source.
      if (geoPt && node.id !== 'node:src' && (rows.length === 0 || onSelectTarget)) {
        const rawList =
          Array.isArray(geoPt.clusterTargets) && geoPt.clusterTargets.length >= 1
            ? geoPt.clusterTargets
            : [geoPt];
        const merged = dedupePhysicalGeoTargets(rawList);
        for (const m of merged) {
          const opt = matchSourceOption(
            sourcePicker.availableSources,
            m.primary.targetHostId || (m.primary.id.startsWith('ptgt_') ? m.primary.id : undefined),
            m.name
          );
          const sid = opt?.id || null;
          const hostId = m.primary.targetHostId || sid;
          const chosen = m.entries.find(line => line.id === routeTargetId || line.targetId === routeTargetId);
          const targetLineKey = `tgt:${(chosen ?? m.primary).id}`;
          const existing = hostId && rows.find((row) => row.hostId === hostId || row.sourceId === hostId);
          if (existing) {
            existing.targetLineKey = targetLineKey;
            if (!isBackboneMode) {
              existing.v4 = m.v4 ? fmtRawCompactStackRtt(m.v4) : null;
              existing.v6 = m.v6 ? fmtRawCompactStackRtt(m.v6) : null;
              existing.worstState = suppressAlerts ? 'healthy' : effectiveAlertState(pickWorstTargetSub(m.entries).health);
            }
            continue;
          }
          const fam = String(m.primary.family || '').trim().toLowerCase();
          const v4 = m.v4
            ? fmtRawCompactStackRtt(m.v4)
            : !m.v6 && fam === 'ipv4'
              ? fmtRawCompactStackRtt(m.primary)
              : null;
          const v6 = m.v6
            ? fmtRawCompactStackRtt(m.v6)
            : !m.v4 && fam === 'ipv6'
              ? fmtRawCompactStackRtt(m.primary)
              : null;
          const fallback = !v4 && !v6 ? fmtRawCompactStackRtt(m.primary) : null;
          const tel = lookupHostTelemetry(telemetryIdx, sid || m.primary.targetHostId || m.primary.id, opt?.name || m.name);
          rows.push({
            key: sid ? `src:${sid}` : targetLineKey,
            targetLineKey,
            name: opt?.name || m.name,
            sourceId: sid,
            hostId: hostId || tel?.id || undefined,
            lat: opt?.lat ?? m.primary.lat,
            lon: opt?.lon ?? m.primary.lon,
            worstState: suppressAlerts
              ? 'healthy'
              : pickWorstHealthState([
                  opt?.worst_state,
                  effectiveAlertState(m.v4?.health),
                  effectiveAlertState(m.v6?.health),
                  effectiveAlertState(m.primary.health),
                ]),
            isCurrent: Boolean(sid && sid === activeId),
            hasChinaNet: Boolean(tel?.hasChinaNet || opt?.hasChinaNet),
            v4,
            v6,
            fallback,
            telemetry: tel,
          });
        }
      }

      if (rows.length === 0) return null;

      // 可选源排在前面，不可选仅目标排在后面
      rows.sort((a, b) => {
        if (Boolean(a.sourceId) !== Boolean(b.sourceId)) return a.sourceId ? -1 : 1;
        return 0;
      });

      const pos = screenPos || { x: 240, y: 180, boxW: 640, boxH: 420 };
      pickerSeqRef.current += 1;
      return {
        uid: `${iata || label}#${pickerSeqRef.current}`,
        iata,
        label,
        x: pos.x,
        y: pos.y,
        boxW: pos.boxW,
        boxH: pos.boxH,
        anchorRect: screenPos?.anchorRect,
        avoidRect: screenPos?.avoidRect,
        metricHint,
        items: rows,
      };
    },
    [sourcePicker, backboneGraph, resolvedBackbone, metricLabel, source?.iata, telemetryIdx, suppressAlerts, onSelectTarget, routeTargetId]
  );

  const handleInlineFocusNodeChange = useCallback(
    (node: GlobeNodeItem | null) => {
      if (!node) return; // 巡展两站飞行过渡期间保留上一站，避免外层代表节点卡抖动
      const bbCluster = backboneGraph?.clusterByNodeId?.get(node.id);
      const geoPt = node.data as GeoNodePoint | undefined;
      const code = String(
        bbCluster?.iata ||
          geoPt?.iata ||
          (node.id === 'node:src' ? source?.iata : '') ||
          ''
      )
        .trim()
        .toUpperCase();
      if (code) {
        setFocusedInlineIata(code);
      }
    },
    [backboneGraph, source?.iata]
  );

  // 将当前展示城市及该 IATA 下全球延迟最优的代表节点同步给外层
  const lastFocusedSigRef = useRef<string>('');
  const onFocusedClusterChangeRef = useRef(onFocusedClusterChange);
  onFocusedClusterChangeRef.current = onFocusedClusterChange;
  useEffect(() => {
    if (!onFocusedClusterChangeRef.current) return;
    const activeIata = inlinePicker?.iata || focusedInlineIata || '';
    const bbNodes = backbone?.nodes && backbone.nodes.length > 0 ? backbone.nodes : resolvedBackbone?.nodes || [];
    if (!activeIata || bbNodes.length === 0) {
      if (lastFocusedSigRef.current !== 'null') {
        lastFocusedSigRef.current = 'null';
        onFocusedClusterChangeRef.current(null);
      }
      return;
    }
    const rep = pickRepresentativeBackboneNode(bbNodes, activeIata, metricLabel);
    if (!rep) {
      if (lastFocusedSigRef.current !== 'null') {
        lastFocusedSigRef.current = 'null';
        onFocusedClusterChangeRef.current(null);
      }
      return;
    }
    const sig = `${rep.iata}|${rep.bestNode.id}|${rep.bestMs.toFixed(2)}|${rep.v4Ms.toFixed(2)}|${rep.v6Ms.toFixed(2)}|${rep.nodeCount}|${rep.peerCount}|${metricLabel}`;
    if (sig === lastFocusedSigRef.current) return;
    lastFocusedSigRef.current = sig;
    onFocusedClusterChangeRef.current(rep);
  }, [inlinePicker?.iata, focusedInlineIata, backbone?.nodes, resolvedBackbone?.nodes, metricLabel]);

  type PeerRoute = { sourceId: string; peer: BackboneNodeData };
  const [pendingPeer, setPendingPeer] = useState<(PeerRoute & { reverse?: PeerRoute; request?: number }) | null>(null);
  const [routeNotice, setRouteNotice] = useState('');

  const openSingleNode = useCallback((picker: PinnedCityPicker) => {
    if (picker.items.length !== 1 || !onSelectTarget) return false;
    const row = picker.items[0];
    if (row.isCurrent) {
      if (!onInspectSource || detailPanelOpen) return false;
      onInspectSource();
    } else {
      const target = targetByKey.get(row.targetLineKey ?? row.key) ?? targetByKey.get(`host:${row.hostId}`);
      if (!target || (detailPanelOpen && (target.id === routeTargetId || target.targetId === routeTargetId))) return false;
      onSelectTarget(target);
    }
    setInlinePicker(null);
    setFsPicker(null);
    setFsOpen(false);
    return true;
  }, [detailPanelOpen, onInspectSource, onSelectTarget, routeTargetId, targetByKey]);

  const handleSelectNode = useCallback(
    (node: GlobeNodeItem, screenPos?: GlobeSelectScreenPos) => {
      setPendingPeer(null);
      setRouteNotice('');
      if (onMiniNodeClick) {
        const bbCluster = backboneGraph?.clusterByNodeId?.get(node.id);
        const geoPt = node.data as GeoNodePoint | undefined;
        const iata = String(
          bbCluster?.iata ||
            geoPt?.iata ||
            (node.id === 'node:src' ? source?.iata : '') ||
            ''
        )
          .trim()
          .toUpperCase();
        onMiniNodeClick({
          iata: iata || undefined,
          label: iata || bbCluster?.label || geoPt?.name || node.label || undefined,
          lat: bbCluster?.lat ?? geoPt?.lat ?? node.lat,
          lon: bbCluster?.lon ?? geoPt?.lon ?? node.lon,
          nodeId: node.id,
        });
        return;
      }
      if (sourcePicker) {
        const pos = screenPos && viewportInsetRight > 0
          ? { ...screenPos, boxW: Math.max(1, screenPos.boxW - viewportInsetRight) } : screenPos;
        const next = buildCityPicker(node, pos, isInlineBackbone);
        if (next && !openSingleNode(next)) {
          setInlinePicker((prev) =>
            prev && prev.iata && prev.iata === next.iata && prev.label === next.label ? null : next
          );
          if (next.iata) setFocusedInlineIata(next.iata);
        }
        return;
      }
      if (!onSelectTarget || !node.data) return;
      onSelectTarget(node.data as GeoNodePoint);
    },
    [onMiniNodeClick, backboneGraph, source?.iata, sourcePicker, buildCityPicker, isInlineBackbone, onSelectTarget, viewportInsetRight, openSingleNode]
  );

  // 响应小地图点击联动：主大地球平滑飞向目标城市并自动触发点击展开 P4 详情浮窗
  useEffect(() => {
    if (isCompact || !externalFocusCity || !externalFocusCity.nonce) return;
    if (externalFocusCity.nonce === lastExtFocusNonceRef.current) return;
    lastExtFocusNonceRef.current = externalFocusCity.nonce;
    pauseInline();
    skipNextResetClearRef.current = false;

    const wantIata = String(externalFocusCity.iata || '').trim().toUpperCase();
    const matched =
      inlineGraph.nodes.find((n) => {
        if (externalFocusCity.nodeId && n.id === externalFocusCity.nodeId) return true;
        const bbCl = backboneGraph?.clusterByNodeId?.get(n.id);
        const gp = n.data as GeoNodePoint | undefined;
        const nIata = String(bbCl?.iata || gp?.iata || (n.id === 'node:src' ? source?.iata : '') || '')
          .trim()
          .toUpperCase();
        if (wantIata && nIata && nIata === wantIata) return true;
        return (
          Math.abs(n.lat - externalFocusCity.lat) < 0.35 &&
          Math.abs(n.lon - externalFocusCity.lon) < 0.35
        );
      }) ||
      ({
        id: externalFocusCity.nodeId || `ext:${wantIata || externalFocusCity.nonce}`,
        lon: externalFocusCity.lon,
        lat: externalFocusCity.lat,
        label: wantIata || externalFocusCity.label || '节点',
        color: '#007AFF',
      } as GlobeNodeItem);

    const targetLat = matched.lat;
    const targetLon = matched.lon;
    if (Number.isFinite(targetLat) && Number.isFinite(targetLon) && (targetLat !== 0 || targetLon !== 0)) {
      setExternalFlight({
        key: `ext|${externalFocusCity.nonce}|${wantIata}|${targetLat.toFixed(2)},${targetLon.toFixed(2)}`,
        lon: targetLon,
        lat: targetLat,
        zoom: 1.75,
        ripple: true,
      });
    }
    if (wantIata) setFocusedInlineIata(wantIata);

    if (sourcePicker) {
      const boxEl = inlineWrapRef.current;
      const boxW = Math.max(1, (boxEl?.clientWidth || 880) - viewportInsetRight);
      const boxH = boxEl?.clientHeight || (typeof height === 'number' ? height : 540);
      // 相机飞行落点在画布正中，估算居中后的节点+IATA 小标签包围盒，使浮窗从标签外缘优雅弹出不遮挡
      const centerX = boxW * 0.5;
      const centerY = boxH * 0.5;
      const focusGlobeR = Math.max(40, Math.min(boxW * 0.485, boxH * 0.475)) * 1.75;
      const focusAvoidRect = estimateNodeAvoidRect(
        centerX,
        centerY,
        matched.label || wantIata,
        {
          labelPosition: matched.labelPosition,
          hasMTR: matched.hasMTR,
          compact: false,
          nodeSize: matched.size,
          isGateway: matched.gateway,
          cx: centerX,
          globeR: focusGlobeR,
        }
      );
      const next = buildCityPicker(
        matched,
        { x: centerX, y: centerY, boxW, boxH, avoidRect: focusAvoidRect },
        isInlineBackbone
      );
      if (next && !openSingleNode(next)) {
        setInlinePicker(next);
        if (next.iata) setFocusedInlineIata(next.iata);
      }
    }
  }, [
    isCompact,
    externalFocusCity,
    inlineGraph.nodes,
    backboneGraph,
    source?.iata,
    sourcePicker,
    buildCityPicker,
    isInlineBackbone,
    openSingleNode, viewportInsetRight,
    height,
  ]);

  useEffect(() => {
    setRouteNotice('');
  }, [sourcePicker?.activeSourceId, focusRegion, topology, routeTargetId]);

  useEffect(() => {
    if (!pendingPeer) return;
    // 用户已回到全网或做过新的选择时，慢请求不能再打开上一次点击的链路。
    if (sourcePicker?.activeSourceId !== pendingPeer.sourceId || topology === 'backbone' ||
        (pendingPeer.request !== undefined && lockSourceNonce !== pendingPeer.request)) {
      setPendingPeer(null);
      return;
    }
    if (loading || targetSourceId !== pendingPeer.sourceId || source?.id !== pendingPeer.sourceId) return;
    const peer = pendingPeer.peer;
    const target = findMeasuredPeer(targets, peer);
    if (!target && pendingPeer.reverse && sourcePicker?.availableSources.some(s => s.id === pendingPeer.reverse?.sourceId)) {
      sourcePicker.onSelectSource(pendingPeer.reverse.sourceId);
      setPendingPeer({ ...pendingPeer.reverse, request: topology ? (lockSourceNonce ?? 0) + 1 : undefined });
      return;
    }
    setPendingPeer(null);
    if (target) onSelectTarget?.(target);
    else setRouteNotice(`当前观测源及筛选条件下没有到 ${peer.name} 的探测线路`);
  }, [pendingPeer, sourcePicker, loading, targetSourceId, source?.id, targets, onSelectTarget, topology, lockSourceNonce]);

  const handleSelectArc = useCallback((arc: GlobeArcItem, pos: GlobeSelectScreenPos) => {
    if (!onSelectTarget) return;
    setFsOpen(false);
    setFsPicker(null);
    setInlinePicker(null);
    setRouteNotice('');
    if (arc.data) {
      setPendingPeer(null);
      const target = arc.data as GeoNodePoint;
      // 已选的弧只带实际线路。多主机共用的未选弧复用城市菜单，避免自动跳到延迟最低的主机。
      if (topology && target.clusterTargets && dedupePhysicalGeoTargets(target.clusterTargets).length > 1) {
        const node = standardGraph.nodes.find(n => n.arcId === arc.id);
        if (node) return handleSelectNode(node, pos);
      }
      onSelectTarget(target);
      return;
    }
    if (!arc.endpoints || !resolvedBackbone || !sourcePicker) return;
    const [a, b] = arc.endpoints.map(id => backboneGraph?.clusterByNodeId?.get(id));
    if (!a || !b) return;
    const pairs = resolvedBackbone.edges.flatMap(edge => {
      const left = a.nodes.find(n => n.id === edge.from_id || n.id === edge.to_id);
      const right = b.nodes.find(n => n.id === edge.from_id || n.id === edge.to_id);
      return left && right ? [[left, right], [right, left]] : [];
    });
    const choices = pairs.map(([node, peer]) => ({
      option: matchSourceOption(sourcePicker.availableSources, node.id, node.name), node, peer,
    })).filter(pair => pair.option);
    const current = choices.filter(pair => pair.option?.id === sourcePicker.activeSourceId);
    const choice = current.find(pair => findMeasuredPeer(targets, pair.peer)) ?? current[0] ?? choices[0];
    if (!choice?.option) {
      setRouteNotice('该骨干线路的两端均不在可选观测源中');
      return;
    }
    if (topology || choice.option.id !== sourcePicker.activeSourceId) sourcePicker.onSelectSource(choice.option.id);
    const reverseSource = matchSourceOption(sourcePicker.availableSources, choice.peer.id, choice.peer.name);
    setPendingPeer({
      sourceId: choice.option.id, peer: choice.peer,
      request: topology ? (lockSourceNonce ?? 0) + 1 : undefined,
      reverse: reverseSource ? { sourceId: reverseSource.id, peer: choice.node } : undefined,
    });
  }, [onSelectTarget, backboneGraph, resolvedBackbone, sourcePicker, targets, topology, lockSourceNonce, standardGraph.nodes, handleSelectNode]);

  const handleFullscreenSelectNode = useCallback(
    (node: GlobeNodeItem, screenPos?: GlobeSelectScreenPos) => {
      if (sourcePicker) {
        const next = buildCityPicker(node, screenPos, isFsBackbone);
        if (next && !openSingleNode(next)) {
          setFsPicker((prev) =>
            prev && prev.iata && prev.iata === next.iata && prev.label === next.label ? null : next
          );
        }
        return;
      }
      if (!onSelectTarget || !node.data) return;
      setFsOpen(false);
      onSelectTarget(node.data as GeoNodePoint);
    },
    [sourcePicker, buildCityPicker, isFsBackbone, onSelectTarget, openSingleNode]
  );

  const handlePickSourceFromOverlay = useCallback(
    (item: PickerNodeRow, closeOverlay: () => void, closeFsAfterPick: boolean) => {
      if (!item.sourceId || !sourcePicker) return;
      lastInternalPickAtRef.current = Date.now();
      setSourceLocked(true);
      setInlinePreviewActive(false);
      setFsPreviewActive(false);
      setPickedTarget({ id: item.sourceId, lat: item.lat, lon: item.lon });
      setLockEpoch((e) => e + 1);
      sourcePicker.onSelectSource(item.sourceId);
      closeOverlay();
      if (closeFsAfterPick) setFsOpen(false);
    },
    [sourcePicker]
  );

  const closeInlinePicker = useCallback(() => setInlinePicker(null), []);
  const closeFsPicker = useCallback(() => setFsPicker(null), []);
  const handleSelectInlineSource = useCallback(
    (item: PickerNodeRow) => handlePickSourceFromOverlay(item, closeInlinePicker, false),
    [handlePickSourceFromOverlay, closeInlinePicker]
  );
  const handleSelectFsSource = useCallback(
    (item: PickerNodeRow) => handlePickSourceFromOverlay(item, closeFsPicker, true),
    [handlePickSourceFromOverlay, closeFsPicker]
  );
  const handleFsOpenChinaNet = useMemo(
    () =>
      onOpenChinaNet
        ? (hostId: string) => {
            onOpenChinaNet(hostId);
            setFsOpen(false);
          }
        : undefined,
    [onOpenChinaNet]
  );
  const handleFsOpenHostDetail = useMemo(
    () =>
      onOpenHostDetail
        ? (hostId: string) => {
            onOpenHostDetail(hostId);
            setFsOpen(false);
          }
        : undefined,
    [onOpenHostDetail]
  );

  return (
    <>
      <div
        ref={inlineWrapRef}
        className="relative w-full min-w-0"
        style={typeof height === 'string' ? { height, flex: '1 1 0%', minHeight: 0 } : undefined}
      >
      {routeNotice && (
        <button type="button" role="status" onClick={() => setRouteNotice('')}
          className="absolute bottom-3 left-3 z-20 hm-pill-btn px-3 py-1 text-xs">
          {routeNotice} ×
        </button>
      )}
      <Globe3DCanvas
        arcs={inlineGraph.arcs}
        nodes={inlineGraph.nodes}
        cameraTarget={focusRegion !== 'GLOBAL' ? standardGraph.cameraTarget :
          fitOverview ? { ...inlineGraph.cameraTarget, zoom: 1 } : inlineGraph.cameraTarget}
        fitOverview={fitOverview && focusRegion === 'GLOBAL'}
        insetRegion={insetRegion}
        viewportInsetRight={viewportInsetRight}
        viewportInsetTop={viewportInsetTop}
        controlsTopOffset={controlsTopOffset}
        viewRegion={`${focusRegion}|${regionFocusRequest}`}
        cameraResetKey={resetKey}
        cameraLock={cameraLock}
        focusFlight={externalFlight}
        onPauseAutoRotate={pauseInline}
        resumeTourLabel={topology ? topology === 'source' ? '返回全网并开始巡展' : '开始全网巡展' : undefined}
        onResumeAutoRotate={handleResumeAutoRotate}
        height={height}
        light={light}
        interactive={inlineInteractive}
        compact={isCompact}
        autoTour={effectiveAutoTour}
        paused={fsOpen}
        onAutoPreviewChange={setInlinePreviewActive}
        onFocusNodeChange={onFocusedClusterChange ? handleInlineFocusNodeChange : undefined}
        suppressTooltip={Boolean(inlinePicker || inlinePickerExiting)}
        suspendAutoRotate={Boolean(inlinePicker)}
        previewBadgeLabel={previewBadgeLabel}
        loading={loading}
        loadingLabel={loadingLabel}
        onSelectNode={onMiniNodeClick || sourcePicker || onSelectTarget ? handleSelectNode : undefined}
        onSelectArc={!onMiniNodeClick && onSelectTarget ? handleSelectArc : undefined}
        onClickEmpty={inlinePicker ? closeInlinePicker : undefined}
        overlay={
          <AnimatedCityPickerOverlay
            picker={inlinePicker}
            sourcePicker={sourcePicker}
            telemetryIdx={telemetryIdx}
            light={light}
            suppressAlerts={suppressAlerts}
            compactBox={isCompact}
            prefersReducedMotion={prefersReducedMotion}
            onSelectSourceItem={handleSelectInlineSource}
            onInspectSource={onInspectSource}
            targetByKey={targetByKey}
            onSelectTarget={onSelectTarget}
            onSelectTrace={onSelectTrace}
            routeTargetId={routeTargetId}
            insetTop={viewportInsetTop}
            onOpenChinaNet={onOpenChinaNet}
            onOpenHostDetail={onOpenHostDetail}
            onClose={closeInlinePicker}
            onExitingChange={setInlinePickerExiting}
          />
        }
        extraTopRight={
          showFullscreenBtn && !globeWindow ? (
            <GlassButton
              size="sm"
              icon={<Maximize2 />}
              onClick={() => { pauseInline(); setFsOpen(true); }}
              className="w-8 !px-0"
              title="全屏查看 3D 地球"
              aria-label="全屏查看 3D 地球"
            />
          ) : undefined
        }
      />
      </div>

      {!globeWindow && showFullscreenBtn && (
        <ChartFullscreenModal
          open={fsOpen}
          onClose={() => setFsOpen(false)}
          title={fullscreenTitle || regionTitle}
        >
          <div className="flex-1 min-h-0 w-full flex flex-col">
            <Globe3DCanvas
              arcs={fsGraph.arcs}
              nodes={fsGraph.nodes}
              cameraTarget={fsGraph.cameraTarget}
              viewRegion={`${focusRegion}|${regionFocusRequest}`}
              cameraResetKey={`${resetKey}|fs`}
              cameraLock={cameraLock}
              onPauseAutoRotate={pauseFullscreen}
              onResumeAutoRotate={handleResumeAutoRotate}
              height="100%"
              light={light}
              interactive
              autoTour={effectiveAutoTour}
              onAutoPreviewChange={setFsPreviewActive}
              suppressTooltip={Boolean(fsPicker || fsPickerExiting)}
              suspendAutoRotate={Boolean(fsPicker)}
              previewBadgeLabel={previewBadgeLabel}
              loading={loading}
              loadingLabel={loadingLabel}
              onSelectNode={sourcePicker || onSelectTarget ? handleFullscreenSelectNode : undefined}
              onSelectArc={onSelectTarget ? handleSelectArc : undefined}
              onClickEmpty={fsPicker ? closeFsPicker : undefined}
              overlay={
                <AnimatedCityPickerOverlay
                  picker={fsPicker}
                  sourcePicker={sourcePicker}
                  telemetryIdx={telemetryIdx}
                  light={light}
                  suppressAlerts={suppressAlerts}
                  compactBox={false}
                  prefersReducedMotion={prefersReducedMotion}
                  onSelectSourceItem={handleSelectFsSource}
                  onInspectSource={onInspectSource && (() => { setFsOpen(false); onInspectSource(); })}
                  targetByKey={targetByKey}
                  onSelectTarget={onSelectTarget && ((point) => { onSelectTarget(point); setFsOpen(false); })}
                  onSelectTrace={onSelectTrace && ((point) => { onSelectTrace(point); setFsOpen(false); })}
                  routeTargetId={routeTargetId}
                  onOpenChinaNet={handleFsOpenChinaNet}
                  onOpenHostDetail={handleFsOpenHostDetail}
                  onClose={closeFsPicker}
                  onExitingChange={setFsPickerExiting}
                />
              }
              fullBleed
            />
          </div>
        </ChartFullscreenModal>
      )}
    </>
  );
};

export const WorldGeoMap = React.memo(WorldGeoMapInner);
WorldGeoMap.displayName = 'WorldGeoMap';
