import { buildPublicGlobalTargetKey } from '../utils/networkLabels';
import { makePublicPinKey, publicRouteKey } from '../utils/networkPublicTraces';
import { PublicTraceButton } from './network/PublicTraceButton';
import { useNetworkSeries, type PublicSeriesTarget } from '../hooks/useNetworkSeries';
import { sampleLiveLatencyDots } from '../utils/latencyScatter';
import React, { useCallback, useDeferredValue, useEffect, useMemo, useRef, useState } from 'react';
import { Activity, Eye, RotateCcw, X } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { StatusPill } from './ui/GlassSurface';
import {
  escapeHtml,
  fmtLatency,
  isProbeTimeout,
  latencyColor,
} from '../api';
import { EChart } from './EChart';
import { SegmentedControl } from './SegmentedControl';
import { ChartLoadingSkeleton, LoadingPill, TopLoadingBar } from './ui/LoadingState';
import {
  PeakClipSlider,
  SmokePingChart,
  buildIncidentAnnotationSeries,
  computePeakClipCap,
  baselineAxisGutter,
  type ChartIncidentAnnotation,
  type SmokePingLineItem,
} from './SmokePingChart';
import { useIsMobile } from '../hooks/useMediaQuery';
import type { ECharts, EChartsCoreOption } from '../utils/echartsCore';
import { formatLossPct, lossTextClassName } from '../utils/networkColors';
import { formatChartLineTitle } from '../utils/networkLabels';
import {
  effectiveAlertState,
  healthStateColor,
  healthStateMeta,
  isAlertState,
  isSevereState,
  type LinkHealthInfo,
  type LinkLiveStats,
} from '../utils/linkHealth';

export type PublicGlobalMetricStat = 'p50' | 'p95' | 'max';

export interface PublicGlobalTargetItem {
  public_target_id?: string;
  peer_public_id?: string;
  trace_targets?: Partial<Record<'ipv4' | 'ipv6', string>>;
  trace_enabled?: boolean;
  target_id?: string;
  target_name: string;
  category?: string;
  region?: string;
  iata?: string;
  city?: string;
  protocol?: string;
  family?: string;
  lat?: number;
  lon?: number;
  p50_ms?: number;
  mean_ms?: number;
  p95_ms?: number;
  max_ms?: number;
  min_ms?: number;
  loss_pct?: number;
  route_mode?: string;
  status?: string;
  live?: LinkLiveStats;
  health?: LinkHealthInfo;
}

export interface PublicGlobalTLSChartProps {
  familyFilter: 'ipv4' | 'ipv6';
  setFamilyFilter: (family: 'ipv4' | 'ipv6') => void;
  sourcePublicId: string;
  sourceLabel: string;
  targets: PublicGlobalTargetItem[];
  traceActions: ReadonlyMap<string, () => void>;
  metricStat: PublicGlobalMetricStat;
  lightTheme: boolean;
  /** 来自 3D 地球点击联动的聚焦目标 key 列表（null 表示显示全部） */
  selectedFocusKeys: string[] | null;
  /** 聚焦提示文案（如 IATA 或目标节点名） */
  selectedFocusLabel?: string;
  onClearFocus: () => void;
  /** 悬停或单线聚焦图例胶囊时回调目标 public_target_id，供 3D 地球同步高亮 */
  onSelectRoute?: (publicTargetId: string | null) => void;
  onHighlightTargetId?: (publicTargetId: string | null) => void;
}

export { buildPublicGlobalTargetKey } from '../utils/networkLabels';

const DARK_PALETTE = [
  '#38bdf8',
  '#34d399',
  '#a78bfa',
  '#fbbf24',
  '#fb7185',
  '#2dd4bf',
  '#60a5fa',
  '#f472b6',
  '#f97316',
  '#a3e635',
  '#e879f9',
  '#22d3ee',
  '#facc15',
  '#818cf8',
  '#4ade80',
  '#f87171',
];

const LIGHT_PALETTE = [
  '#0284c7',
  '#059669',
  '#7c3aed',
  '#d97706',
  '#e11d48',
  '#0d9488',
  '#2563eb',
  '#db2777',
  '#ea580c',
  '#65a30d',
  '#c026d3',
  '#0891b2',
  '#ca8a04',
  '#4f46e5',
  '#16a34a',
  '#dc2626',
];

const MAX_FETCH_LINES = 24;

interface RawSeriesSample {
  ts_ms: number;
  sent_count?: number;
  success_count?: number;
  timeout_count?: number;
  loss_pct?: number;
  status_code?: string;
  min_ms?: number;
  mean_ms?: number;
  p50_ms?: number;
  p95_ms?: number;
  max_ms?: number;
  stddev_ms?: number;
  raw_samples_ms?: number[];
  hist_buckets?: number[];
}

function pickSummaryMetric(item: PublicGlobalTargetItem, stat: PublicGlobalMetricStat): number {
  if (stat === 'p50') {
    const p50 = Number(item.p50_ms ?? 0);
    if (p50 > 0) return p50;
    const mean = Number(item.mean_ms ?? 0);
    if (mean > 0) return mean;
    return Number(item.p95_ms ?? 0);
  }
  if (stat === 'max') {
    return Number(item.max_ms ?? item.p95_ms ?? item.p50_ms ?? item.mean_ms ?? 0);
  }
  return Number(item.p95_ms ?? item.p50_ms ?? item.mean_ms ?? 0);
}

function pickSampleMetric(s: RawSeriesSample, stat: PublicGlobalMetricStat): number | null {
  if (s.status_code === 'icmp_unavailable') return null;
  const loss = Number(s.loss_pct ?? 0);
  if (loss >= 100) return null;
  let val = 0;
  if (stat === 'p50') {
    val = Number(s.p50_ms && s.p50_ms > 0 ? s.p50_ms : s.mean_ms ?? s.p95_ms ?? 0);
  } else if (stat === 'max') {
    val = Number(s.max_ms ?? s.p95_ms ?? s.mean_ms ?? 0);
  } else {
    val = Number(s.p95_ms ?? s.p50_ms ?? s.mean_ms ?? 0);
  }
  if (!Number.isFinite(val) || val <= 0) return null;
  return Number(val.toFixed(2));
}

function estimateStepMs(samples: RawSeriesSample[]): number {
  if (samples.length < 2) return 60_000;
  const diffs: number[] = [];
  for (let i = 1; i < samples.length; i++) {
    const d = samples[i].ts_ms - samples[i - 1].ts_ms;
    if (d > 0 && d < 3600_000) diffs.push(d);
  }
  if (diffs.length === 0) return 60_000;
  diffs.sort((a, b) => a - b);
  return diffs[Math.floor(diffs.length * 0.5)];
}

function formatTooltipClock(tsMs: number, spanMs: number): string {
  const d = new Date(tsMs);
  const pad = (n: number) => String(n).padStart(2, '0');
  const time = `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
  if (spanMs > 20 * 3600 * 1000) {
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${time}`;
  }
  return time;
}

function formatRttCompact(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '—';
  if (ms >= 10) return `${ms.toFixed(1)} ms`;
  return `${ms.toFixed(2)} ms`;
}

const PublicGlobalTLSChartInner: React.FC<PublicGlobalTLSChartProps> = ({
  familyFilter, setFamilyFilter,
  sourcePublicId,
  sourceLabel,
  targets,
  traceActions,
  metricStat,
  lightTheme,
  selectedFocusKeys,
  selectedFocusLabel,
  onClearFocus,
  onHighlightTargetId,
  onSelectRoute,
}) => {
  const isMobile = useIsMobile();
  const [rangeHours, setRangeHours] = useState<number>(6);
  const [customWindow, setCustomWindow] = useState<{ fromMs: number; toMs: number } | null>(null);
  const [viewMode, setViewMode] = useState<'overlay' | 'cards'>('overlay');
  const [drawMode, setDrawMode] = useState<'line' | 'scatter'>('line');
  const [peakClip, setPeakClip] = useState<number>(0);
  const deferredPeakClip = useDeferredValue(peakClip);
  const [hiddenKeys, setHiddenKeys] = useState<Set<string>>(() => new Set());
  const [soloKey, setSoloKey] = useState<string | null>(null);
  const chartRef = useRef<ECharts | null>(null);
  const hoveredKeyRef = useRef<string | null>(null);
  const liveRoundBudget = Math.max(1, Math.min(600, Math.ceil(
    (customWindow ? customWindow.toMs - customWindow.fromMs : rangeHours * 3600_000) / 15_000
  )));

  const dispatchSeriesHover = useCallback((nextKey: string | null) => {
    const prevKey = hoveredKeyRef.current;
    if (prevKey === nextKey) return;
    hoveredKeyRef.current = nextKey;
    const chart = chartRef.current;
    if (!chart || chart.isDisposed?.()) return;
    try {
      if (prevKey) {
        chart.dispatchAction({ type: 'downplay', seriesName: prevKey });
      }
      if (nextKey) {
        chart.dispatchAction({ type: 'highlight', seriesName: nextKey });
      }
    } catch {
      // 忽略图表尚未就绪或销毁边界异常
    }
  }, []);

  const prevSourceRef = useRef(sourcePublicId);

  // 切换观测源时重置本地交互与序列缓存
  useEffect(() => {
    if (prevSourceRef.current !== sourcePublicId) {
      prevSourceRef.current = sourcePublicId;
      dispatchSeriesHover(null);
      setHiddenKeys(new Set());
      setSoloKey(null);
      setCustomWindow(null);
      setPeakClip(0);
      onHighlightTargetId?.(null);
    }
  }, [sourcePublicId, onHighlightTargetId, dispatchSeriesHover]);

  // 当 3D 地球或共因态势条传入新的聚焦目标时，清掉手动 solo/hidden 并按需自动切换协议栈
  const focusKeySet = useMemo(() => {
    if (!selectedFocusKeys || selectedFocusKeys.length === 0) return null;
    return new Set(selectedFocusKeys);
  }, [selectedFocusKeys]);

  const focusSignature = useMemo(
    () => (selectedFocusKeys && selectedFocusKeys.length > 0 ? selectedFocusKeys.slice().sort().join(',') : ''),
    [selectedFocusKeys]
  );

  // 优先展示 TLS 互测节点；若当前观测源无 TLS 目标，则回退展示全部直连目标；
  // 若外部聚焦了非 TLS 全球异常目标，将其一并纳入，防止空匹配。
  const { baseTargets, isTLSOnly, hasV4, hasV6 } = useMemo(() => {
    const valid = (targets || []).filter((t) => Boolean(t?.public_target_id || t?.target_id));
    const tlsList = valid.filter((t) => String(t.protocol || '').trim().toLowerCase() === 'tls');
    const focusedNonTls =
      tlsList.length > 0 && focusKeySet
        ? valid.filter(
            (t) =>
              String(t.protocol || '').trim().toLowerCase() !== 'tls' &&
              focusKeySet.has(buildPublicGlobalTargetKey(t))
          )
        : [];
    const chosen =
      tlsList.length > 0
        ? focusedNonTls.length > 0
          ? [...tlsList, ...focusedNonTls]
          : tlsList
        : valid;
    // 去重（防止同一 public_target_id|protocol|family 重复）
    const seen = new Set<string>();
    const deduped: PublicGlobalTargetItem[] = [];
    let v4 = false;
    let v6 = false;
    for (const item of chosen) {
      const k = buildPublicGlobalTargetKey(item);
      if (seen.has(k)) continue;
      seen.add(k);
      const fam = String(item.family || 'ipv4').trim().toLowerCase();
      if (fam === 'ipv6') v6 = true;
      else v4 = true;
      deduped.push(item);
    }
    return {
      baseTargets: deduped,
      isTLSOnly: tlsList.length > 0 && focusedNonTls.length === 0,
      hasV4: v4,
      hasV6: v6,
    };
  }, [targets, focusKeySet]);

  const lastAutoFocusSigRef = useRef<string>('');
  const focusFamilyInfo = useMemo(() => {
    if (!focusKeySet) return { v4: false, v6: false };
    let v4 = false;
    let v6 = false;
    for (const t of baseTargets) {
      if (!focusKeySet.has(buildPublicGlobalTargetKey(t))) continue;
      const fam = String(t.family || 'ipv4').trim().toLowerCase();
      if (fam === 'ipv6') v6 = true;
      else v4 = true;
    }
    return { v4, v6 };
  }, [focusKeySet, baseTargets]);

  useEffect(() => {
    if (!focusSignature || !focusKeySet) {
      lastAutoFocusSigRef.current = '';
      return;
    }
    if (lastAutoFocusSigRef.current === focusSignature) return;
    lastAutoFocusSigRef.current = focusSignature;
    setSoloKey(null);
    setHiddenKeys(new Set());
    if (focusFamilyInfo.v6 && !focusFamilyInfo.v4) {
      setFamilyFilter('ipv6');
    } else if (focusFamilyInfo.v4 && !focusFamilyInfo.v6) {
      setFamilyFilter('ipv4');
    }
  }, [focusSignature, focusKeySet, focusFamilyInfo.v4, focusFamilyInfo.v6, setFamilyFilter]);

  const isDualStack = hasV4 && hasV6;
  const activeFamily: 'ipv4' | 'ipv6' = isDualStack
    ? familyFilter
    : hasV6 && !hasV4
      ? 'ipv6'
      : 'ipv4';

  useEffect(() => {
    if (!hasV4 && hasV6 && familyFilter !== 'ipv6') {
      setFamilyFilter('ipv6');
    } else if (hasV4 && !hasV6 && familyFilter !== 'ipv4') {
      setFamilyFilter('ipv4');
    }
  }, [hasV4, hasV6, familyFilter, setFamilyFilter]);

  // 稳定颜色映射（按目标名称稳定分配，切 IPv4/IPv6 或 15s 刷新延迟排行微调时同节点保持同色）
  const colorByKey = useMemo(() => {
    const palette = lightTheme ? LIGHT_PALETTE : DARK_PALETTE;
    const uniqueNames = Array.from(new Set(baseTargets.map((t) => t.target_name))).sort();
    const colorByName = new Map<string, string>();
    uniqueNames.forEach((name, i) => {
      colorByName.set(name, palette[i % palette.length]);
    });
    const map = new Map<string, string>();
    for (const t of baseTargets) {
      const k = buildPublicGlobalTargetKey(t);
      map.set(k, colorByName.get(t.target_name) || palette[0]);
    }
    return map;
  }, [baseTargets, lightTheme]);

  const familyTargets = useMemo(() => {
    const matched = baseTargets.filter(
      (t) => String(t.family || 'ipv4').trim().toLowerCase() === activeFamily
    );
    const pool = matched.length > 0 ? matched : baseTargets;
    if (pool.length <= MAX_FETCH_LINES || !focusKeySet) {
      return pool.slice(0, MAX_FETCH_LINES);
    }
    // 聚焦目标优先保留，避免被 MAX_FETCH_LINES 截断
    const focused = pool.filter((t) => focusKeySet.has(buildPublicGlobalTargetKey(t)));
    if (focused.length === 0) return pool.slice(0, MAX_FETCH_LINES);
    const rest = pool.filter((t) => !focusKeySet.has(buildPublicGlobalTargetKey(t)));
    return [...focused, ...rest].slice(0, MAX_FETCH_LINES);
  }, [baseTargets, activeFamily, focusKeySet]);

  // 仅拉取当前可见曲线，重新显示时补拉对应时间窗。
  const pendingAutoFamilySwitch = Boolean(
    focusSignature &&
      lastAutoFocusSigRef.current !== focusSignature &&
      ((activeFamily === 'ipv4' && focusFamilyInfo.v6 && !focusFamilyInfo.v4) ||
        (activeFamily === 'ipv6' && focusFamilyInfo.v4 && !focusFamilyInfo.v6))
  );

  const activeFetchTargets = useMemo(() => {
    if (soloKey) {
      return familyTargets.filter((t) => buildPublicGlobalTargetKey(t) === soloKey);
    }
    if (focusKeySet) {
      const inFamily = familyTargets.filter((t) => focusKeySet.has(buildPublicGlobalTargetKey(t)));
      if (inFamily.length > 0) return inFamily;
      // 若新传入的聚焦目标位于另一协议栈，等待自动切换 familyFilter 生效，不误拉当前栈；
      // 若用户随后手动切回另一协议栈，则正常回退补拉当前栈曲线
      return pendingAutoFamilySwitch ? [] : familyTargets;
    }
    if (hiddenKeys.size > 0) {
      return familyTargets.filter((t) => !hiddenKeys.has(buildPublicGlobalTargetKey(t)));
    }
    return familyTargets;
  }, [familyTargets, soloKey, focusKeySet, pendingAutoFamilySwitch, hiddenKeys]);

  const seriesTargets = useMemo<PublicSeriesTarget[]>(() => activeFetchTargets.map((target) => ({
    key: buildPublicGlobalTargetKey(target),
    source_public_id: sourcePublicId,
    public_target_id: String(target.public_target_id || target.target_id || ''),
    protocol: String(target.protocol || 'tls').toLowerCase(),
    family: String(target.family || 'ipv4').toLowerCase(),
    include_meta: true,
  })), [sourcePublicId, activeFetchTargets]);

  const {
    samples: seriesMap, meta: seriesMetaMap, window: windowRange, loading, hasLoadedOnce, error: seriesError,
  } = useNetworkSeries<RawSeriesSample>({
    scope: 'public',
    enabled: Boolean(sourcePublicId),
    targets: seriesTargets,
    window: customWindow,
    hours: rangeHours,
    rangeKey: JSON.stringify([sourcePublicId, customWindow ?? rangeHours]),
    maintainHistory: true,
  });

  // 计算当前实际显示在图上的曲线集合
  const visibleKeySet = useMemo(() => {
    const allKeys = familyTargets.map(buildPublicGlobalTargetKey);
    if (soloKey && allKeys.includes(soloKey)) {
      return new Set([soloKey]);
    }
    if (focusKeySet) {
      const matched = allKeys.filter((k) => focusKeySet.has(k) && !hiddenKeys.has(k));
      if (matched.length > 0) return new Set(matched);
      // 若地球选中的目标全属于另一协议栈：待自动切栈时返回空集避免闪烁，手动切栈后回退显示全部
      const anyMatched = allKeys.filter((k) => focusKeySet.has(k));
      if (anyMatched.length > 0) return new Set(anyMatched);
      if (pendingAutoFamilySwitch) return new Set();
    }
    const out = new Set<string>();
    for (const k of allKeys) {
      if (!hiddenKeys.has(k)) out.add(k);
    }
    return out;
  }, [familyTargets, soloKey, focusKeySet, hiddenKeys, pendingAutoFamilySwitch]);

  const activeTargets = useMemo(
    () => familyTargets.filter((t) => visibleKeySet.has(buildPublicGlobalTargetKey(t))),
    [familyTargets, visibleKeySet]
  );

  const isFilteredByUser =
    Boolean(soloKey) || hiddenKeys.size > 0 || Boolean(focusKeySet && focusKeySet.size > 0);

  const traceLines = useMemo(() => {
    if (!traceActions.size) return [];
    // 聚焦时只列出图中线路。全部链路模式允许查看未进入 TLS 趋势前 24 名的已发布目标。
    const pool = isFilteredByUser ? activeTargets : isDualStack ? targets.filter(t => t.family === activeFamily) : targets;
    const seen = new Set<string>();
    return pool.flatMap(target => {
      if (!target.public_target_id || target.peer_public_id || target.trace_enabled !== true) return [];
      const key = makePublicPinKey(sourcePublicId, buildPublicGlobalTargetKey(target));
      if (seen.has(key)) return [];
      seen.add(key);
      const onOpenRouteTrace = traceActions.get(key);
      return onOpenRouteTrace ? [{
        key, label: target.target_name, protocol: target.protocol, family: target.family, onOpenRouteTrace,
      }] : [];
    });
  }, [traceActions, isFilteredByUser, activeTargets, targets, sourcePublicId, isDualStack, activeFamily]);

  const resetVisibility = useCallback(() => {
    setSoloKey(null);
    setHiddenKeys(new Set());
    if (focusKeySet) onClearFocus();
    onHighlightTargetId?.(null);
  }, [focusKeySet, onClearFocus, onHighlightTargetId]);

  const handleTogglePill = useCallback(
    (key: string) => {
      // 如果当前有地球聚焦，单击任何胶囊时先展开为显式 hiddenKeys 状态再切换，便于继续多选对比
      if (focusKeySet) {
        const allKeys = familyTargets.map(buildPublicGlobalTargetKey);
        const curVisible = new Set(visibleKeySet);
        if (curVisible.has(key)) {
          if (curVisible.size <= 1) {
            onClearFocus();
            setHiddenKeys(new Set());
            setSoloKey(null);
            return;
          }
          curVisible.delete(key);
        } else {
          curVisible.add(key);
        }
        onClearFocus();
        setSoloKey(null);
        setHiddenKeys(new Set(allKeys.filter((k) => !curVisible.has(k))));
        return;
      }

      if (soloKey) {
        if (soloKey === key) {
          setSoloKey(null);
          setHiddenKeys(new Set());
          onHighlightTargetId?.(null);
        } else {
          const allKeys = familyTargets.map(buildPublicGlobalTargetKey);
          const nextVisible = new Set([soloKey, key]);
          setSoloKey(null);
          setHiddenKeys(new Set(allKeys.filter((k) => !nextVisible.has(k))));
        }
        return;
      }

      setHiddenKeys((prev) => {
        const allKeys = familyTargets.map(buildPublicGlobalTargetKey);
        const next = new Set(prev);
        if (next.has(key)) {
          next.delete(key);
        } else {
          // 防止把最后一条可见曲线藏空：若只剩它自己可见则一键恢复全部
          const remainCount = allKeys.filter((k) => !next.has(k) && k !== key).length;
          if (remainCount === 0) {
            return new Set();
          }
          next.add(key);
        }
        return next;
      });
    },
    [familyTargets, focusKeySet, onClearFocus, onHighlightTargetId, soloKey, visibleKeySet]
  );

  // Selecting or clearing a single line moves the globe. Hover only changes its highlight.
  const soloTarget = soloKey ? familyTargets.find(t => buildPublicGlobalTargetKey(t) === soloKey) : undefined;
  const soloTargetId = soloTarget ? String(soloTarget.public_target_id || soloTarget.target_id || '') : null;
  const previousSoloTarget = useRef<string | null>(null);
  useEffect(() => {
    if (previousSoloTarget.current === soloTargetId) return;
    previousSoloTarget.current = soloTargetId;
    onSelectRoute?.(soloTargetId);
  }, [soloTargetId, onSelectRoute]);

  const handleSoloPill = useCallback(
    (key: string, pubTargetId: string, e: React.MouseEvent) => {
      e.stopPropagation();
      if (focusKeySet) onClearFocus();
      setHiddenKeys(new Set());
      const next = soloKey === key ? null : key;
      setSoloKey(next);
      onHighlightTargetId?.(next ? pubTargetId : null);
    },
    [focusKeySet, onClearFocus, onHighlightTargetId, soloKey]
  );

  // 计算削峰上限（仅当开启削峰时遍历可见曲线的有效点，避免常规渲染无效全量排序）
  const clipResult = useMemo(() => {
    if (deferredPeakClip <= 0) {
      return { capMs: null, clippedCount: 0, naturalMax: 0, naturalMin: 0 };
    }
    const vals: number[] = [];
    for (const t of activeTargets) {
      const k = buildPublicGlobalTargetKey(t);
      const samples = seriesMap[k] || [];
      for (const s of samples) {
        if (drawMode === 'scatter' && Array.isArray(s.raw_samples_ms) && s.raw_samples_ms.length > 0) {
          for (const rv of s.raw_samples_ms) {
            if (typeof rv === 'number' && Number.isFinite(rv) && rv > 0) vals.push(rv);
          }
        } else {
          const v = pickSampleMetric(s, metricStat);
          if (v !== null) vals.push(v);
        }
      }
    }
    return computePeakClipCap(vals, deferredPeakClip);
  }, [activeTargets, seriesMap, metricStat, drawMode, deferredPeakClip]);

  const metricLabel: 'P50' | 'P95' | 'MAX' =
    metricStat === 'p50' ? 'P50' : metricStat === 'max' ? 'MAX' : 'P95';

  // 统计当前可见曲线是否已有任意采样点
  const totalSampleCount = useMemo(() => {
    let cnt = 0;
    for (const t of activeTargets) {
      const arr = seriesMap[buildPublicGlobalTargetKey(t)];
      if (arr) cnt += arr.length;
    }
    return cnt;
  }, [activeTargets, seriesMap]);

  // 独立缓存折线 / 均匀散点采样结果（与 hover / 主题 / 布局完全解耦，零重复采样）
  const preparedSeriesData = useMemo(() => {
    const singleLine = activeTargets.length === 1;
    const lineByKey = new Map<
      string,
      {
        lineData: Array<
          | [number, null]
          | { value: [number, number]; loss: number; p50?: number; p95?: number; max?: number }
        >;
        lossMarkers: Array<{ value: [number, number]; loss: number; label: string }>;
      }
    >();
    const scatterByKey = new Map<string, Array<[number, number, number]>>();

    for (const t of activeTargets) {
      const key = buildPublicGlobalTargetKey(t);
      const samples = seriesMap[key] || [];
      if (drawMode === 'line') {
        const stepMs = estimateStepMs(samples);
        const maxGapMs = Math.max(stepMs * 3.5, 5 * 60_000);
        const lineData: Array<
          | [number, null]
          | { value: [number, number]; loss: number; p50?: number; p95?: number; max?: number }
        > = [];
        const lossMarkers: Array<{ value: [number, number]; loss: number; label: string }> = [];
        let prevTs = 0;

        for (const s of samples) {
          if (prevTs > 0 && s.ts_ms - prevTs > maxGapMs) {
            lineData.push([Math.round((prevTs + s.ts_ms) / 2), null]);
          }
          const v = pickSampleMetric(s, metricStat);
          const loss = Number(s.loss_pct ?? 0);
          if (v === null) {
            if (lineData.length > 0) {
              const last = lineData[lineData.length - 1];
              if (!Array.isArray(last) || last[1] !== null) {
                lineData.push([s.ts_ms, null]);
              }
            }
          } else {
            lineData.push({
              value: [s.ts_ms, v],
              loss,
              p50: s.p50_ms && s.p50_ms > 0 ? s.p50_ms : s.mean_ms,
              p95: s.p95_ms,
              max: s.max_ms,
            });
            if (loss >= 2 && (clipResult.capMs === null || v <= clipResult.capMs)) {
              lossMarkers.push({ value: [s.ts_ms, v], loss, label: t.target_name });
            }
          }
          prevTs = s.ts_ms;
        }
        const trimmedLoss =
          lossMarkers.length > 80
            ? lossMarkers.filter((_, i) => i % Math.ceil(lossMarkers.length / 80) === 0)
            : lossMarkers;
        lineByKey.set(key, { lineData, lossMarkers: trimmedLoss });
      } else {
        const inputPoints = samples.map((s) => {
          const loss = Number(s.loss_pct ?? 0);
          const unavail = s.status_code === 'icmp_unavailable' || loss >= 100;
          const rawOk = Array.isArray(s.raw_samples_ms)
            ? s.raw_samples_ms.filter((v) => typeof v === 'number' && Number.isFinite(v) && v > 0)
            : [];
          const mean = pickSampleMetric(s, metricStat);
          return {
            ts: s.ts_ms,
            valid: !unavail && (rawOk.length > 0 || mean !== null),
            loss,
            rawOk,
            meanMs: mean,
            minMs: s.min_ms && s.min_ms > 0 ? s.min_ms : mean,
            maxMs: s.max_ms && s.max_ms > 0 ? s.max_ms : mean,
          };
        });
        const sampled = sampleLiveLatencyDots(
          inputPoints,
          liveRoundBudget,
          singleLine ? 5000 : Math.max(240, Math.floor(2600 / activeTargets.length)),
          clipResult.capMs
        );
        scatterByKey.set(
          key,
          sampled.samples.map((p) => [p.ts, p.rtt, p.loss])
        );
      }
    }

    return { lineByKey, scatterByKey };
  }, [activeTargets, seriesMap, drawMode, metricStat, clipResult.capMs, liveRoundBudget]);

  // 视图或系列集合变化时清理残留 hover 高亮引用
  useEffect(() => {
    hoveredKeyRef.current = null;
  }, [drawMode, viewMode, activeFamily, soloKey, hiddenKeys]);

  // 构建叠加折线 / 散点 ECharts option（不含 hoveredKey，hover 高亮走 dispatchAction 零重算）
  const overlayOption: EChartsCoreOption = useMemo(() => {
    const spanMs = Math.max(60_000, windowRange.toMs - windowRange.fromMs);
    const axisLabelColor = lightTheme ? '#475569' : '#94a3b8';
    const splitLineColor = lightTheme ? 'rgba(15, 23, 42, 0.07)' : 'rgba(148, 163, 184, 0.10)';
    const axisLineColor = lightTheme ? 'rgba(15, 23, 42, 0.14)' : 'rgba(148, 163, 184, 0.20)';
    const crossColor = lightTheme ? 'rgba(2, 132, 199, 0.45)' : 'rgba(56, 189, 248, 0.45)';
    const tooltipBg = lightTheme ? 'rgba(255, 255, 255, 0.95)' : 'rgba(15, 20, 32, 0.94)';
    const tooltipBorder = lightTheme ? 'rgba(15, 23, 42, 0.12)' : 'rgba(255, 255, 255, 0.14)';
    const tooltipText = lightTheme ? '#0f172a' : '#f1f5f9';
    const tooltipMuted = lightTheme ? '#64748b' : '#94a3b8';

    const series: any[] = [];
    const seriesMetaByName = new Map<
      string,
      { label: string; family: string; proto: string; color: string; iata: string; suppressed: boolean }
    >();

    const singleLine = activeTargets.length === 1;

    for (const t of activeTargets) {
      const key = buildPublicGlobalTargetKey(t);
      const color = colorByKey.get(key) || '#38bdf8';
      const fam = String(t.family || 'ipv4').toLowerCase();
      const proto = String(t.protocol || '').toLowerCase();
      const seriesName = key;
      const isSup = Boolean(t.health?.suppressed);
      seriesMetaByName.set(seriesName, {
        label: t.target_name,
        family: fam.toUpperCase(),
        proto: proto.toUpperCase(),
        color,
        iata: t.iata || '',
        suppressed: isSup,
      });

      if (drawMode === 'line') {
        const entry = preparedSeriesData.lineByKey.get(key);
        const lineData = entry?.lineData || [];
        const lossMarkers = entry?.lossMarkers || [];

        series.push({
          id: `line:${key}`,
          name: seriesName,
          type: 'line',
          showSymbol: false,
          symbol: 'circle',
          symbolSize: 4.5,
          smooth: false,
          connectNulls: false,
          clip: true,
          sampling: lineData.length > 900 ? 'lttb' : undefined,
          z: 4,
          itemStyle: { color },
          lineStyle: {
            color,
            width: singleLine ? 2.2 : 1.75,
            opacity: 0.95,
          },
          areaStyle: singleLine
            ? {
                color: {
                  type: 'linear',
                  x: 0,
                  y: 0,
                  x2: 0,
                  y2: 1,
                  colorStops: [
                    { offset: 0, color: lightTheme ? `${color}2b` : `${color}38` },
                    { offset: 1, color: `${color}02` },
                  ],
                },
              }
            : undefined,
          emphasis: {
            focus: 'series',
            lineStyle: { width: 2.8, opacity: 1 },
          },
          blur: {
            lineStyle: { opacity: 0.18 },
            itemStyle: { opacity: 0.18 },
          },
          data: lineData,
        });

        // 仅在未抑制且高丢包（>=2%）采样点叠加轻量警示圆点，不干扰常规折线清晰度
        if (!isSup && lossMarkers.length > 0) {
          series.push({
            id: `loss:${key}`,
            name: `__loss__${seriesName}`,
            type: 'scatter',
            silent: true,
            clip: true,
            z: 6,
            symbol: 'circle',
            symbolSize: 4.5,
            itemStyle: {
              color: '#f43f5e',
              borderColor: lightTheme ? '#ffffff' : '#0f172a',
              borderWidth: 1,
              opacity: 0.9,
            },
            blur: {
              itemStyle: { opacity: 0.12 },
            },
            tooltip: { show: false },
            data: lossMarkers,
          });
        }
      } else {
        const scatterData = preparedSeriesData.scatterByKey.get(key) || [];

        series.push({
          id: `scatter:${key}`,
          name: seriesName,
          type: 'scatter',
          clip: true,
          large: scatterData.length > 800,
          symbolSize: singleLine ? 3.8 : 3.2,
          z: 4,
          itemStyle: {
            color,
            opacity: singleLine ? 0.72 : 0.62,
          },
          emphasis: {
            focus: 'series',
            scale: 1.45,
            itemStyle: { opacity: 0.96 },
          },
          blur: {
            itemStyle: { opacity: 0.12 },
          },
          data: scatterData,
        });
      }
    }

    const collectedIncidents: ChartIncidentAnnotation[] = [];
    for (const t of activeTargets) {
      if (t.health?.suppressed) continue;
      const k = buildPublicGlobalTargetKey(t);
      const incs = seriesMetaMap[k]?.incidents;
      if (!incs || incs.length === 0) continue;
      for (const inc of incs) {
        collectedIncidents.push({
          ...inc,
          lineKey: k,
          lineLabel: t.target_name,
        });
      }
    }
    const singleMeta =
      singleLine && activeTargets[0]
        ? seriesMetaMap[buildPublicGlobalTargetKey(activeTargets[0])]
        : undefined;
    const singleBaselineP50 =
      singleMeta?.baselineP50Ms ??
      (singleLine && activeTargets[0]?.health?.baseline_p50_ms && activeTargets[0].health.baseline_p50_ms > 0
        ? activeTargets[0].health.baseline_p50_ms
        : undefined);
    const singleBaselineMad =
      singleMeta?.baselineMadMs ??
      (singleLine && activeTargets[0]?.health?.baseline_mad_ms && activeTargets[0].health.baseline_mad_ms >= 0
        ? activeTargets[0].health.baseline_mad_ms
        : undefined);
    const incidentOverlay = buildIncidentAnnotationSeries({
      incidents: collectedIncidents,
      baselineP50Ms: singleBaselineP50,
      baselineMadMs: singleLine ? singleBaselineMad : undefined,
      showBaselineBand: singleLine,
      xAxisMin: windowRange.fromMs,
      xAxisMax: windowRange.toMs,
      spanMs,
      cap: clipResult.capMs,
      light: lightTheme,
      mergeOverlapping: !singleLine,
    });
    const hasIncidentVisual = incidentOverlay.visibleSpans.length > 0;
    const allSeries = [
      ...(incidentOverlay.backdropSeries ? [incidentOverlay.backdropSeries] : []),
      ...series,
      ...(incidentOverlay.topBarSeries ? [incidentOverlay.topBarSeries] : []),
    ];

    return {
      animation: false,
      grid: {
        top: hasIncidentVisual ? (isMobile ? 20 : 24) : isMobile ? 16 : 20,
        right: baselineAxisGutter(singleBaselineP50, clipResult.capMs, isMobile ? 12 : 20),
        bottom: isMobile ? 28 : 32,
        left: isMobile ? 44 : 54,
        containLabel: false,
      },
      tooltip:
        drawMode === 'line'
          ? {
              trigger: 'axis',
              confine: true,
              backgroundColor: tooltipBg,
              borderColor: tooltipBorder,
              borderWidth: 1,
              padding: [8, 10],
              textStyle: { color: tooltipText, fontSize: 11.5 },
              axisPointer: {
                type: 'line',
                lineStyle: { color: crossColor, width: 1, type: 'dashed' },
              },
              formatter: (params: any) => {
                const items: any[] = Array.isArray(params) ? params : params ? [params] : [];
                const rows: Array<{
                  label: string;
                  family: string;
                  color: string;
                  val: number;
                  loss: number;
                  suppressed: boolean;
                }> = [];
                let tsMs = 0;

                for (const p of items) {
                  if (!p || typeof p.seriesName !== 'string' || p.seriesName.startsWith('__loss__')) {
                    continue;
                  }
                  const meta = seriesMetaByName.get(p.seriesName);
                  if (!meta) continue;
                  const rawVal = Array.isArray(p.value) ? p.value[1] : p.data?.value?.[1];
                  const rawTs = Array.isArray(p.value) ? p.value[0] : p.data?.value?.[0];
                  if (!tsMs && typeof rawTs === 'number') tsMs = rawTs;
                  if (typeof rawVal !== 'number' || !Number.isFinite(rawVal)) continue;
                  const loss = typeof p.data?.loss === 'number' ? p.data.loss : 0;
                  rows.push({
                    label: meta.label,
                    family: meta.family,
                    color: meta.color,
                    val: rawVal,
                    loss,
                    suppressed: meta.suppressed,
                  });
                }

                if (rows.length === 0) return '';
                rows.sort((a, b) => a.val - b.val);
                const clock = escapeHtml(formatTooltipClock(tsMs, spanMs));
                const hitSpan =
                  tsMs > 0
                    ? incidentOverlay.visibleSpans.find(
                        (sp) => tsMs >= sp.clippedStart && tsMs <= sp.clippedEnd
                      )
                    : undefined;
                const hitHtml = hitSpan
                  ? (() => {
                      const sm = healthStateMeta(hitSpan.state);
                      const col = healthStateColor(hitSpan.state, lightTheme);
                      return `<div style="display:flex;align-items:center;gap:5px;margin-bottom:4px;font-size:10px;font-weight:600;color:${col}"><span style="width:6px;height:6px;border-radius:9999px;background:${col};flex:none"></span><span>${escapeHtml(sm.label)}${hitSpan.ongoing ? ' · 进行中' : ''}</span></div>`;
                    })()
                  : '';
                const header = `<div style="display:flex;align-items:center;justify-content:space-between;gap:14px;margin-bottom:5px;padding-bottom:4px;border-bottom:1px solid ${tooltipBorder};font-size:11px;color:${tooltipMuted};font-family:monospace"><span>${clock}</span><span>${escapeHtml(metricLabel)} · ${escapeHtml(activeFamily.toUpperCase())}</span></div>${hitHtml}`;
                const body = rows
                  .map((r) => {
                    const lossCol = r.suppressed
                      ? tooltipMuted
                      : r.loss >= 2
                        ? '#f43f5e'
                        : '#f59e0b';
                    const lossHtml =
                      r.loss > 0
                        ? `<span style="color:${lossCol};font-size:10px;margin-left:6px">PLR ${escapeHtml(formatLossPct(r.loss))}</span>`
                        : '';
                    const clippedMark =
                      clipResult.capMs !== null && r.val > clipResult.capMs
                        ? `<span style="color:#f59e0b;font-size:9.5px;margin-left:3px" title="超出当前削峰上限">▲</span>`
                        : '';
                    return `<div style="display:flex;align-items:center;justify-content:space-between;gap:14px;margin-top:2.5px;line-height:1.35">
                      <span style="display:inline-flex;align-items:center;gap:6px;min-width:0">
                        <span style="width:7px;height:7px;border-radius:9999px;background:${r.color};flex:none"></span>
                        <span style="white-space:nowrap">${escapeHtml(r.label)}</span>
                      </span>
                      <span style="font-family:monospace;font-weight:600;white-space:nowrap">${escapeHtml(formatRttCompact(r.val))}${clippedMark}${lossHtml}</span>
                    </div>`;
                  })
                  .join('');
                return `${header}${body}`;
              },
            }
          : {
              trigger: 'item',
              confine: true,
              backgroundColor: tooltipBg,
              borderColor: tooltipBorder,
              borderWidth: 1,
              padding: [6, 9],
              textStyle: { color: tooltipText, fontSize: 11.5 },
              formatter: (p: any) => {
                if (!p) return '';
                const meta = seriesMetaByName.get(p.seriesName);
                if (!meta) return '';
                const arr = Array.isArray(p.value) ? p.value : [];
                const rawTs = Number(arr[0]);
                const rawRtt = arr.length >= 2 && arr[1] != null ? Number(arr[1]) : Number.NaN;
                const rawLoss = Number(arr[2]);
                const ts = Number.isFinite(rawTs) && rawTs > 0 ? rawTs : 0;
                const rtt = Number.isFinite(rawRtt) && rawRtt > 0 ? rawRtt : Number.NaN;
                const loss = Number.isFinite(rawLoss) && rawLoss > 0 ? rawLoss : 0;
                const lossCol = meta.suppressed
                  ? tooltipMuted
                  : loss >= 2
                    ? '#f43f5e'
                    : '#f59e0b';
                const lossHtml =
                  loss > 0
                    ? `<span style="color:${lossCol};margin-left:8px">PLR ${escapeHtml(formatLossPct(loss))}</span>`
                    : '';
                return `<div style="font-size:10.5px;color:${tooltipMuted};font-family:monospace;margin-bottom:2px">${ts > 0 ? escapeHtml(formatTooltipClock(ts, spanMs)) : '—'}</div>
                  <div style="display:flex;align-items:center;gap:6px;font-weight:600">
                    <span style="width:7px;height:7px;border-radius:9999px;background:${meta.color}"></span>
                    <span>${escapeHtml(meta.label)}</span>
                  </div>
                  <div style="font-family:monospace;margin-top:2px"><b>${escapeHtml(formatRttCompact(rtt))}</b>${lossHtml}</div>`;
              },
            },
      xAxis: {
        type: 'time',
        min: windowRange.fromMs,
        max: windowRange.toMs,
        axisLine: { lineStyle: { color: axisLineColor } },
        axisTick: { show: false },
        axisLabel: { color: axisLabelColor, fontSize: 10.5, fontFamily: 'monospace' },
        splitLine: { show: true, lineStyle: { color: splitLineColor, type: 'dashed' } },
      },
      yAxis: {
        type: 'value',
        scale: singleLine,
        min: singleLine ? undefined : 0,
        max: clipResult.capMs !== null ? clipResult.capMs : undefined,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: {
          color: axisLabelColor,
          fontSize: 10.5,
          fontFamily: 'monospace',
          formatter: (v: number) => `${v % 1 === 0 ? v : v.toFixed(1)}`,
        },
        name: 'ms',
        nameGap: 6,
        nameTextStyle: {
          color: axisLabelColor,
          fontSize: 10,
          fontFamily: 'monospace',
          align: 'right',
          padding: [0, 6, 0, 0],
        },
        splitLine: { lineStyle: { color: splitLineColor } },
      },
      series: allSeries,
    };
  }, [
    activeTargets,
    preparedSeriesData,
    seriesMetaMap,
    colorByKey,
    windowRange,
    lightTheme,
    drawMode,
    metricLabel,
    clipResult.capMs,
    activeFamily,
    isMobile,
  ]);

  // 独立分卡模式的 SmokePingLineItem 组装
  const smokePingLines: SmokePingLineItem[] = useMemo(() => {
    if (viewMode !== 'cards') return [];
    return activeTargets.map((t) => {
      const key = buildPublicGlobalTargetKey(t);
      const proto = String(t.protocol || 'tls').toLowerCase();
      const fam = String(t.family || 'ipv4').toLowerCase();
      const pubId = String(t.public_target_id || t.target_id || '');
      const displayLabel = formatChartLineTitle(sourceLabel, t.target_name);
      const sMeta = seriesMetaMap[key];
      return {
        key,
        label: displayLabel,
        sourceHostId: sourcePublicId,
        sourceHostName: sourceLabel,
        targetName: t.target_name,
        targetIATA: t.iata,
        protocol: proto,
        family: fam,
        incidents: t.health?.suppressed ? undefined : sMeta?.incidents,
        suppressAlertVisual: Boolean(t.health?.suppressed),
        baselineP50Ms:
          sMeta?.baselineP50Ms ??
          (t.health?.baseline_p50_ms && t.health.baseline_p50_ms > 0 ? t.health.baseline_p50_ms : undefined),
        baselineMadMs:
          sMeta?.baselineMadMs ??
          (t.health?.baseline_mad_ms && t.health.baseline_mad_ms >= 0 ? t.health.baseline_mad_ms : undefined),
        liveRoundBudget,
        samples: (seriesMap[key] || []).map((s) => ({
          ts_ms: s.ts_ms,
          target_id: pubId,
          target_name: displayLabel,
          protocol: proto,
          family: fam,
          sent_count: Number(s.sent_count ?? 0),
          success_count: Number(s.success_count ?? 0),
          timeout_count: Number(s.timeout_count ?? 0),
          loss_pct: Number(s.loss_pct ?? 0),
          status_code: String(s.status_code || 'ok'),
          min_ms: Number(s.min_ms ?? 0),
          mean_ms: Number(s.mean_ms ?? 0),
          p50_ms: s.p50_ms,
          max_ms: Number(s.max_ms ?? 0),
          p95_ms: Number(s.p95_ms ?? 0),
          stddev_ms: Number(s.stddev_ms ?? 0),
          raw_samples_ms: s.raw_samples_ms,
          hist_buckets: s.hist_buckets,
        })),
      };
    });
  }, [viewMode, activeTargets, seriesMap, seriesMetaMap, sourceLabel, sourcePublicId, liveRoundBudget]);

  const titlePrefix = isTLSOnly ? 'TLS 节点延迟趋势' : '节点延迟趋势';
  const chartHeight = isMobile ? 240 : 350;

  if (baseTargets.length === 0) {
    return (
      <div className="hm-card p-8 text-center text-xs text-[var(--hm-muted)]">
        当前观测源暂无可展示的全球节点延迟数据
      </div>
    );
  }

  return (
    <div className="hm-card relative overflow-hidden p-4 md:p-5 space-y-3.5">
      {loading && <TopLoadingBar className="absolute top-0 inset-x-0" />}
      {/* 顶部工具栏（与 PublicCardHeader 统一 28px 基准行高） */}
      <div className="flex flex-wrap items-center justify-between gap-2.5 min-h-[28px]">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <Activity className="size-4 text-hm-accent shrink-0" />
          <h3 className="text-sm font-semibold tracking-tight text-[var(--hm-text)] truncate">
            {titlePrefix} · {sourceLabel || '—'}
          </h3>
          <StatusPill tone="neutral" className="font-mono">
            {activeTargets.length === familyTargets.length
              ? `${familyTargets.length} 条${isTLSOnly ? ' TLS' : '链路'}`
              : `${activeTargets.length}/${familyTargets.length} 条`}
          </StatusPill>
          <PublicTraceButton lines={traceLines} />

          {focusKeySet && focusKeySet.size > 0 && (
            <GlassButton
              size="sm"
              material="tinted"
              icon={<X />}
              onClick={resetVisibility}
              className="hm-primary !h-7 !px-2.5 text-[11px]"
              title="取消地球节点聚焦，恢复显示全部曲线"
            >
              已聚焦 {selectedFocusLabel || `${activeTargets.length} 个目标`}
            </GlassButton>
          )}

          {!focusKeySet && isFilteredByUser && (
            <GlassButton
              size="sm"
              icon={<RotateCcw />}
              iconPosition="start"
              onClick={resetVisibility}
              className="!h-7 !px-2.5 text-[11px]"
            >
              显示全部
            </GlassButton>
          )}

          {seriesError && <StatusPill tone="warn">{seriesError}</StatusPill>}
          {loading && (
            <LoadingPill
              inline
              compact
              label={hasLoadedOnce ? '更新中' : '加载中'}
            />
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {isDualStack && (
            <SegmentedControl
              size="xs"
              mono
              value={activeFamily}
              aria-label="公开延迟地址族"
              onChange={v => {
                if (v === activeFamily) return;
                setSoloKey(null);
                onHighlightTargetId?.(null);
                dispatchSeriesHover(null);
                if (focusKeySet && !(v === 'ipv4' ? focusFamilyInfo.v4 : focusFamilyInfo.v6)) onClearFocus();
                setFamilyFilter(v as 'ipv4' | 'ipv6');
              }}
              options={[
                { value: 'ipv4', label: 'IPv4' },
                { value: 'ipv6', label: 'IPv6' },
              ]}
            />
          )}

          <SegmentedControl
            size="xs"
            value={viewMode}
            onChange={(v) => setViewMode(v as 'overlay' | 'cards')}
            options={[
              { value: 'overlay', label: isMobile ? '叠加' : '叠加折线' },
              { value: 'cards', label: isMobile ? '分卡' : '独立分卡' },
            ]}
          />

          {viewMode === 'overlay' && (
            <SegmentedControl
              size="xs"
              value={drawMode}
              onChange={(v) => setDrawMode(v as 'line' | 'scatter')}
              options={[
                { value: 'line', label: '折线' },
                { value: 'scatter', label: '散点' },
              ]}
            />
          )}

          {customWindow && (
            <GlassButton
              size="sm"
              icon={<RotateCcw />}
              iconPosition="start"
              onClick={() => setCustomWindow(null)}
              className="!px-3 font-mono text-[11px] tabular-nums text-hm-accent"
              title="点击恢复相对时间范围"
            >
              {new Date(customWindow.fromMs).toLocaleTimeString('zh-CN', {
                hour12: false,
                hour: '2-digit',
                minute: '2-digit',
              })}
              {' ~ '}
              {new Date(customWindow.toMs).toLocaleTimeString('zh-CN', {
                hour12: false,
                hour: '2-digit',
                minute: '2-digit',
              })}
              {' · 还原'}
            </GlassButton>
          )}

          <SegmentedControl
            size="xs"
            mono
            value={customWindow ? '' : String(rangeHours)}
            onChange={(v) => {
              setCustomWindow(null);
              setRangeHours(Number(v));
            }}
            options={[
              { value: '1', label: '1h' },
              { value: '6', label: '6h' },
              { value: '24', label: '24h' },
            ]}
          />
        </div>
      </div>

      {viewMode === 'overlay' && (
        <div className="flex">
          <PeakClipSlider compact value={peakClip} onChange={setPeakClip}
            capMs={clipResult.capMs} clippedCount={clipResult.clippedCount} />
        </div>
      )}

      {/* 主图表区 */}
      {viewMode === 'overlay' ? (
        (!hasLoadedOnce || totalSampleCount === 0) && loading ? (
          <ChartLoadingSkeleton
            height={chartHeight}
            label={`正在加载 ${familyTargets.length} 条${isTLSOnly ? ' TLS ' : ''}延迟曲线...`}
          />
        ) : totalSampleCount === 0 ? (
          <div
            style={{ height: Math.min(chartHeight, 220) }}
            className="flex items-center justify-center text-xs text-[var(--hm-muted)] rounded-[14px] border border-dashed border-[var(--hm-border)]"
          >
            该时间范围内暂无有效延迟采样
          </div>
        ) : (
          <EChart
            chartRef={chartRef}
            clearOnKey={drawMode}
            option={overlayOption}
            height={chartHeight}
            allowFullscreen
            fullscreenTitle={`${titlePrefix} · ${sourceLabel || '—'}`}
            fullscreenSubtitle={
              <span className="text-[11px] font-mono text-[var(--hm-muted)]">
                {activeTargets.length} 条曲线 · {metricLabel} ·{' '}
                {drawMode === 'line' ? '折线对比' : '均匀散点'}
              </span>
            }
            onTimeRangeSelect={(f, t) => setCustomWindow({ fromMs: f, toMs: t })}
          />
        )
      ) : (
        <SmokePingChart
          lines={smokePingLines}
          fromMs={windowRange.fromMs}
          toMs={windowRange.toMs}
          metricStat={metricStat}
          peakClip={peakClip}
          onPeakClipChange={setPeakClip}
          loading={loading}
          onTimeRangeSelect={(f, t) => setCustomWindow({ fromMs: f, toMs: t })}
        />
      )}

      {/* 交互式图例胶囊栏（完整保留实时延迟与丢包数值，支持单击显隐 / 悬停联动地球 / 仅看单线） */}
      <div className="pt-2 border-t border-[var(--hm-border)]">
        <div className="flex flex-wrap gap-1.5 sm:gap-2">
          {familyTargets.map((t) => {
            const key = buildPublicGlobalTargetKey(t);
            const pubId = String(t.public_target_id || t.target_id || '');
            const color = colorByKey.get(key) || '#38bdf8';
            const isVisible = visibleKeySet.has(key);
            const isSolo = soloKey === key;
            const curVal = pickSummaryMetric(t, metricStat);
            const loss = Number(t.loss_pct ?? 0);
            const status = String(t.status || '');
            const unavail = status === 'icmp_unavailable';
            const bad = isProbeTimeout(curVal, loss, status);
            const fam = String(t.family || 'ipv4').toLowerCase();
            const p50Text = fmtLatency(
              (Number(t.p50_ms ?? 0) > 0 ? Number(t.p50_ms) : Number(t.mean_ms ?? 0)) ||
                Number(t.p95_ms ?? 0),
              loss,
              status
            );
            const p95Text = fmtLatency(Number(t.p95_ms ?? 0), loss, status);
            const maxText = fmtLatency(Number(t.max_ms ?? t.p95_ms ?? 0), loss, status);
            const suppressed = Boolean(t.health?.suppressed);
            const hState = effectiveAlertState(t.health);
            const showHealthDot = isAlertState(hState) || hState === 'recovering';
            const severe = isSevereState(hState);
            const hMeta = showHealthDot ? healthStateMeta(hState) : null;
            const liveP50 = t.live?.p50_ms && t.live.p50_ms > 0 ? t.live.p50_ms : 0;
            const liveLoss = typeof t.live?.loss_pct === 'number' ? t.live.loss_pct : loss;
            const shownLatencyText =
              hState === 'outage'
                ? '中断'
                : severe && liveP50 > 0
                  ? fmtLatency(liveP50, liveLoss, '')
                  : fmtLatency(curVal, loss, status);
            const shownLoss = severe && t.live ? liveLoss : loss;
            const liveHint =
              hMeta && t.live
                ? ` · 当前${hMeta.label} · 实时(3m) ${hState === 'outage' ? '中断' : `${liveP50 > 0 ? `${liveP50.toFixed(1)}ms` : '—'}`} / PLR ${formatLossPct(liveLoss)}`
                : '';
            const titleHint = `${t.target_name}${t.iata ? ` (${t.iata})` : ''} · ${String(t.protocol || '').toUpperCase()}/${fam.toUpperCase()} · P50 ${p50Text} · P95 ${p95Text} · MAX ${maxText} · PLR ${unavail ? '—' : formatLossPct(loss)}${liveHint}（单击切换显隐，双击仅看）`;

            return (
              <div
                key={key}
                role="button"
                tabIndex={0}
                title={titleHint}
                onClick={() => handleTogglePill(key)}
                onDoubleClick={(e) => handleSoloPill(key, pubId, e)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    handleTogglePill(key);
                  }
                }}
                onMouseEnter={() => {
                  if (isVisible) {
                    dispatchSeriesHover(key);
                    onHighlightTargetId?.(pubId || null);
                  }
                }}
                onMouseLeave={() => {
                  if (hoveredKeyRef.current === key) {
                    dispatchSeriesHover(null);
                  }
                  if (!soloKey) onHighlightTargetId?.(null);
                }}
                className={`group hm-pill-btn px-3 py-1.5 text-xs select-none cursor-pointer tabular-nums ${
                  isVisible
                    ? isSolo
                      ? 'hm-pill-btn-active shadow-xs'
                      : 'text-[var(--hm-text)]'
                    : '!border-transparent opacity-45 hover:opacity-80 text-[var(--hm-muted)]'
                }`}
              >
                <span
                  className="w-2.5 h-2.5 rounded-full shrink-0 transition-transform group-hover:scale-110"
                  style={{
                    backgroundColor: isVisible ? color : 'transparent',
                    border: `2px solid ${color}`,
                  }}
                />
                <span className={`font-medium truncate max-w-[185px] sm:max-w-[220px] ${isVisible ? '' : 'line-through decoration-current/40'}`}>
                  {t.target_name}
                </span>
                {t.peer_public_id && (traceActions.has(publicRouteKey(sourcePublicId, t.peer_public_id, 'ipv4')) ||
                  traceActions.has(publicRouteKey(sourcePublicId, t.peer_public_id, 'ipv6'))) && (
                  <span className="hm-mtr-tag">MTR</span>
                )}
                {hMeta && (
                  <span
                    className={`size-1.5 rounded-full shrink-0 ${hMeta.dotClass}`}
                    aria-label={hMeta.label}
                  />
                )}
                <span
                  className="font-mono font-semibold whitespace-nowrap"
                  style={{
                    color: isVisible
                      ? severe
                        ? healthStateColor(hState, lightTheme)
                        : bad
                          ? suppressed
                            ? '#94a3b8'
                            : lightTheme
                              ? '#FF3B30'
                              : '#FF453A'
                          : latencyColor(curVal, loss, status, suppressed)
                      : undefined,
                  }}
                >
                  {shownLatencyText}
                </span>
                {!unavail && (
                  <span
                    className={`font-mono text-[10.5px] whitespace-nowrap ${
                      !suppressed && shownLoss >= 2
                        ? lossTextClassName(shownLoss)
                        : 'text-[var(--hm-muted)]'
                    }`}
                  >
                    {formatLossPct(shownLoss)}
                  </span>
                )}
                {familyTargets.length >= 2 && (
                  <button
                    type="button"
                    onClick={(e) => handleSoloPill(key, pubId, e)}
                    className={`hidden sm:inline-flex items-center justify-center size-5 rounded-full text-[10px] transition ${
                      isSolo
                        ? 'bg-hm-accent/20 text-hm-accent'
                        : 'opacity-0 group-hover:opacity-100 text-[var(--hm-muted)] hover:text-hm-accent hover:bg-hm-accent/12'
                    }`}
                    title={isSolo ? '取消仅看，恢复全部' : '仅看此节点曲线'}
                    aria-label={isSolo ? `取消仅看 ${t.target_name}` : `仅看 ${t.target_name}`}
                  >
                    <Eye className="w-2.5 h-2.5" />
                  </button>
                )}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
};

export const PublicGlobalTLSChart = React.memo(PublicGlobalTLSChartInner);
PublicGlobalTLSChart.displayName = 'PublicGlobalTLSChart';
