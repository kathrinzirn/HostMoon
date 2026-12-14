import React, { useCallback, useDeferredValue, useEffect, useMemo, useRef, useState } from 'react';
import { CalendarRange, SlidersHorizontal, RotateCcw, Maximize2, MoreHorizontal, Route, Pin, X } from 'lucide-react';
import {
  GlassButton,
  useIsDarkTheme,
} from '@/components/ui/GlassPrimitives';
import { Checkbox, RangeSlider, Switch } from './ui/GlassControls';
import { StatusPill } from './ui/GlassSurface';
import { EChart } from './EChart';
import { ChartFullscreenModal } from './ChartFullscreenModal';
import { SegmentedControl } from './SegmentedControl';
import { Sheet } from './ui/Sheet';
import { ChartLoadingSkeleton } from './ui/LoadingState';
import { useCoarsePointer, useIsMobile, useIsShortLandscape } from '../hooks/useMediaQuery';
import { escapeHtml, fmtMs } from '../api';
import {
  LOSS_COLOR_STOPS,
  formatFullRoutePath,
  formatLossPct,
  lossRateColor,
  lossTextClassName,
  routeBadgeClass,
} from '../utils/networkColors';
import { formatProtocolFamilyTag, formatTLSTooltipBreakdown } from '../utils/networkLabels';
import {
  computeScatterClippedYBounds,
  normalizeScatterClipRange,
  resolveEffectiveScatterBounds,
  sampleLiveLatencyDots,
  sampleUniformLatencyScatter,
  type LatencyScatterSample,
  type ScatterClipRange,
  type ScatterDensityMode,
} from '../utils/latencyScatter';
import {
  HEALTH_STATE_PRIORITY,
  formatDurationSince,
  healthStateColor,
  healthStateMeta,
  normalizeHealthState,
  type LinkHealthState,
  type LinkIncidentItem,
} from '../utils/linkHealth';
export { sampleUniformLatencyScatter };

/** 趋势图异常区段标注项（向后兼容扩展，供 SmokePingChart 与 ChinaISPOverlayChart 共用） */
export interface ChartIncidentAnnotation extends LinkIncidentItem {
  /** 可选：归属线路 key（多线图用于过滤隐藏曲线或精确匹配单图） */
  lineKey?: string;
  /** 可选：脱敏线路标签（严禁包含 IP） */
  lineLabel?: string;
  /** 可选：覆盖状态语义色 */
  color?: string;
}

interface NormalizedIncidentSpan {
  origStartMs: number;
  clippedStart: number;
  clippedEnd: number;
  ongoing: boolean;
  state: LinkHealthState;
  color?: string;
  lineLabel?: string;
}

export function fmtBaselineMs(ms: number): string {
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)}s`;
  return ms >= 100 ? `${Math.round(ms)}ms` : `${ms.toFixed(1)}ms`;
}

export function baselineAxisGutter(ms: number | undefined, cap: number | null, fallback: number): number {
  if (!ms || !Number.isFinite(ms) || ms <= 0 || (cap !== null && ms > cap)) return fallback;
  return Math.max(54, fmtBaselineMs(ms).length * 7 + 12);
}

function fmtOnsetLabel(tsMs: number, spanMs: number): string {
  const d = new Date(tsMs);
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  if (spanMs >= 36 * 3600 * 1000) {
    return `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${hh}:${mm}`;
  }
  return `${hh}:${mm}`;
}

export interface BuildIncidentOverlayParams {
  incidents?: ReadonlyArray<ChartIncidentAnnotation>;
  baselineP50Ms?: number;
  baselineMadMs?: number;
  /** 是否绘制 P50±3·MAD 极浅灰带（仅单线模式启用，多线 Overlay 关闭以免糊） */
  showBaselineBand?: boolean;
  xAxisMin?: number;
  xAxisMax?: number;
  spanMs: number;
  cap: number | null;
  light: boolean;
  /** 是否聚类合并重叠或间隔 ≤2m 的区段（多线共因爆发防底纹叠黑与标签重叠） */
  mergeOverlapping?: boolean;
  xAxisIndex?: number;
  yAxisIndex?: number;
  nowMs?: number;
}

/**
 * 构建 ECharts 后端权威异常区段标注系列（无异常且无基线时返回空数组，零渲染开销）：
 * - `hm_incident_backdrop` (z:1)：markArea 极轻底纹 + 可选 P50±3·MAD 灰带 + markLine 异常起始虚线与基线虚线
 * - `hm_incident_topbar` (z:7)：绘图区顶部 3px 状态色实条（密集曲线中一眼定位）+ 进行中时长微标
 */
export function buildIncidentAnnotationSeries({
  incidents,
  baselineP50Ms,
  baselineMadMs,
  showBaselineBand = false,
  xAxisMin,
  xAxisMax,
  spanMs,
  cap,
  light,
  mergeOverlapping = false,
  xAxisIndex,
  yAxisIndex,
  nowMs,
}: BuildIncidentOverlayParams): {
  backdropSeries: any | null;
  topBarSeries: any | null;
  visibleSpans: NormalizedIncidentSpan[];
} {
  const hasValidBaseline =
    typeof baselineP50Ms === 'number' &&
    Number.isFinite(baselineP50Ms) &&
    baselineP50Ms > 0 &&
    (cap === null || baselineP50Ms <= cap);

  const hasValidBand =
    showBaselineBand &&
    typeof baselineP50Ms === 'number' &&
    Number.isFinite(baselineP50Ms) &&
    baselineP50Ms > 0 &&
    typeof baselineMadMs === 'number' &&
    Number.isFinite(baselineMadMs) &&
    baselineMadMs > 0;

  const rawList = Array.isArray(incidents) ? incidents : [];
  const effectiveNow = nowMs ?? xAxisMax ?? Date.now();
  const minBound = xAxisMin ?? -Infinity;
  const maxBound = xAxisMax ?? effectiveNow;

  const rawSpans: NormalizedIncidentSpan[] = [];
  for (let i = 0; i < rawList.length; i++) {
    const inc = rawList[i];
    if (!inc || !Number.isFinite(inc.start_ms) || inc.start_ms <= 0) continue;
    const state = normalizeHealthState(inc.state);
    if (state === 'healthy' || state === 'unknown') continue;
    const ongoing = inc.end_ms === null || inc.end_ms === undefined;
    const rawEnd = ongoing ? Math.max(maxBound, inc.start_ms + 1000) : Number(inc.end_ms);
    if (!Number.isFinite(rawEnd)) continue;
    if (rawEnd < minBound || inc.start_ms > maxBound) continue;
    const clippedStart = Math.max(inc.start_ms, minBound);
    const clippedEnd = Math.min(rawEnd, maxBound);
    if (clippedEnd < clippedStart) continue;
    rawSpans.push({
      origStartMs: inc.start_ms,
      clippedStart,
      clippedEnd: clippedEnd === clippedStart ? clippedStart + 1000 : clippedEnd,
      ongoing,
      state,
      color: inc.color,
      lineLabel: inc.lineLabel,
    });
  }

  rawSpans.sort((a, b) => a.clippedStart - b.clippedStart || a.origStartMs - b.origStartMs);

  let visibleSpans = rawSpans;
  if (mergeOverlapping && rawSpans.length > 1) {
    const merged: NormalizedIncidentSpan[] = [];
    const mergeGapMs = 120_000;
    for (const cur of rawSpans) {
      const prev = merged[merged.length - 1];
      if (prev && cur.clippedStart <= prev.clippedEnd + mergeGapMs) {
        prev.origStartMs = Math.min(prev.origStartMs, cur.origStartMs);
        prev.clippedEnd = Math.max(prev.clippedEnd, cur.clippedEnd);
        prev.ongoing = prev.ongoing || cur.ongoing;
        if (HEALTH_STATE_PRIORITY[cur.state] > HEALTH_STATE_PRIORITY[prev.state]) {
          prev.state = cur.state;
          prev.color = cur.color;
        }
        prev.lineLabel = undefined;
      } else {
        merged.push({ ...cur });
      }
    }
    visibleSpans = merged;
  }

  if (visibleSpans.length === 0 && !hasValidBaseline && !hasValidBand) {
    return { backdropSeries: null, topBarSeries: null, visibleSpans: [] };
  }

  const markAreaData: any[] = [];
  if (hasValidBand) {
    const bandLo = Math.max(0, baselineP50Ms! - 3 * baselineMadMs!);
    const bandHiRaw = baselineP50Ms! + 3 * baselineMadMs!;
    const bandHi = cap !== null ? Math.min(bandHiRaw, cap) : bandHiRaw;
    if (bandHi > bandLo) {
      markAreaData.push([
        {
          yAxis: bandLo,
          itemStyle: {
            color: light ? 'rgba(100, 116, 139, 0.05)' : 'rgba(148, 163, 184, 0.06)',
            borderWidth: 0,
          },
        },
        { yAxis: bandHi },
      ]);
    }
  }

  const markLineData: any[] = [];
  if (hasValidBaseline) {
    markLineData.push({
      yAxis: baselineP50Ms,
      lineStyle: {
        color: light ? 'rgba(100, 116, 139, 0.55)' : 'rgba(148, 163, 184, 0.52)',
        width: 1,
        type: [4, 4],
      },
      label: {
        show: true, position: 'end', distance: 5,
        formatter: `基线 24h\n${fmtBaselineMs(baselineP50Ms!)}`,
        color: light ? '#475569' : '#cbd5e1', fontSize: 10, lineHeight: 12,
      },
    });
  }

  for (const sp of visibleSpans) {
    const meta = healthStateMeta(sp.state);
    const areaColor = light ? meta.areaLight : meta.areaDark;
    const strokeColor = sp.color || healthStateColor(sp.state, light);

    markAreaData.push([
      {
        xAxis: sp.clippedStart,
        itemStyle: {
          color: areaColor,
          borderWidth: 0,
        },
      },
      { xAxis: sp.clippedEnd },
    ]);

    // 仅当异常起始时刻落在当前时间窗内时绘制起始细虚线（紧凑时间标签由 topBarSeries 按真实像素防重叠绘制）
    if (sp.origStartMs >= minBound && sp.origStartMs <= maxBound) {
      markLineData.push({
        xAxis: sp.origStartMs,
        lineStyle: {
          color: strokeColor,
          width: 1,
          type: [4, 3],
          opacity: light ? 0.72 : 0.78,
        },
        label: { show: false },
      });
    }
  }

  const axisIdx = {
    ...(xAxisIndex !== undefined ? { xAxisIndex } : {}),
    ...(yAxisIndex !== undefined ? { yAxisIndex } : {}),
  };

  const backdropSeries =
    markAreaData.length > 0 || markLineData.length > 0
      ? {
          id: 'hm_incident_backdrop',
          name: '_incidentBackdrop',
          type: 'line',
          ...axisIdx,
          silent: true,
          showSymbol: false,
          animation: false,
          legendHoverLink: false,
          tooltip: { show: false },
          lineStyle: { opacity: 0 },
          itemStyle: { opacity: 0 },
          z: 1,
          // Include the reference in automatic axis extents, even when every visible RTT is on one side.
          data: hasValidBaseline && xAxisMax !== undefined ? [[xAxisMax, baselineP50Ms]] : [],
          ...(markAreaData.length > 0
            ? {
                markArea: {
                  silent: true,
                  animation: false,
                  data: markAreaData,
                },
              }
            : {}),
          ...(markLineData.length > 0
            ? {
                markLine: {
                  silent: true,
                  animation: false,
                  symbol: ['none', 'none'],
                  data: markLineData,
                },
              }
            : {}),
        }
      : null;

  const topBarSeries =
    visibleSpans.length > 0
      ? {
          id: 'hm_incident_topbar',
          name: '_incidentTopBar',
          type: 'custom',
          ...axisIdx,
          silent: true,
          clip: true,
          animation: false,
          legendHoverLink: false,
          tooltip: { show: false },
          z: 7,
          encode: { x: 0, y: -1 },
          data: visibleSpans.map((sp, idx) => [sp.clippedStart, idx]),
          renderItem: (params: any, api: any) => {
            const sp = visibleSpans[params.dataIndex];
            const coordSys = params.coordSys;
            if (!sp || !coordSys) return null;
            const x1Raw = api.coord([sp.clippedStart, 0])[0];
            const x2Raw = api.coord([sp.clippedEnd, 0])[0];
            if (!Number.isFinite(x1Raw) || !Number.isFinite(x2Raw)) return null;
            const x1 = Math.max(coordSys.x, Math.min(coordSys.x + coordSys.width, x1Raw));
            const x2 = Math.max(coordSys.x, Math.min(coordSys.x + coordSys.width, x2Raw));
            const width = Math.max(2, x2 - x1);
            const col = sp.color || healthStateColor(sp.state, light);
            const children: any[] = [
              {
                type: 'rect',
                shape: { x: x1, y: coordSys.y, width, height: 3, r: 1 },
                style: { fill: col, opacity: 0.9 },
              },
            ];
            const labelBg = light ? 'rgba(255,255,255,0.84)' : 'rgba(15,23,42,0.80)';
            const rightBound = coordSys.x + coordSys.width;
            const onsetInView = sp.origStartMs >= minBound && sp.origStartMs <= maxBound;
            const estOnsetW = spanMs >= 36 * 3600 * 1000 ? 92 : 56;
            let onsetLabelDrawnRight = -Infinity;
            if (onsetInView) {
              const ox = api.coord([sp.origStartMs, 0])[0];
              if (Number.isFinite(ox) && ox >= coordSys.x - 1 && ox <= rightBound + 1) {
                const idx = params.dataIndex;
                let tooCloseToPrev = false;
                for (let k = idx - 1; k >= 0; k--) {
                  const prev = visibleSpans[k];
                  if (prev.origStartMs < minBound) break;
                  const px = api.coord([prev.origStartMs, 0])[0];
                  if (Number.isFinite(px) && ox - px < estOnsetW) {
                    tooCloseToPrev = true;
                    break;
                  }
                  if (Number.isFinite(px) && ox - px >= estOnsetW) break;
                }
                if (!tooCloseToPrev) {
                  const txt = fmtOnsetLabel(sp.origStartMs, spanMs);
                  const nearRight = rightBound - ox < estOnsetW + 4;
                  children.push({
                    type: 'text',
                    style: {
                      x: nearRight ? ox - 3 : ox + 3,
                      y: coordSys.y + 6,
                      text: txt,
                      fill: col,
                      font: '600 9.5px ui-monospace,SFMono-Regular,Menlo,monospace',
                      textAlign: nearRight ? 'right' : 'left',
                      textVerticalAlign: 'top',
                      backgroundColor: labelBg,
                      padding: [1, 4],
                      borderRadius: 3,
                    },
                  });
                  onsetLabelDrawnRight = nearRight ? ox : ox + estOnsetW;
                }
              }
            }
            if (sp.ongoing) {
              const dur = formatDurationSince(sp.origStartMs, effectiveNow);
              const ongoingRoomOk = x2 - Math.max(x1, onsetLabelDrawnRight) >= 68;
              if (dur && width >= 66 && (!onsetInView || ongoingRoomOk)) {
                children.push({
                  type: 'text',
                  style: {
                    x: x2 - 4,
                    y: coordSys.y + 6,
                    text: `进行中 ${dur}`,
                    fill: col,
                    font: '600 9.5px ui-monospace,SFMono-Regular,Menlo,monospace',
                    textAlign: 'right',
                    textVerticalAlign: 'top',
                    backgroundColor: labelBg,
                    padding: [1, 4],
                    borderRadius: 3,
                  },
                });
              }
            }
            return { type: 'group', children };
          },
        }
      : null;

  return { backdropSeries, topBarSeries, visibleSpans };
}

export type SmokePingDisplayMode = 'smoke' | 'scatter';

export interface SmokePingSeriesSample {
  ts_ms: number;
  target_id: string;
  target_name: string;
  protocol: string;
  family: string;
  resolved_ip?: string;
  sent_count: number;
  success_count: number;
  timeout_count: number;
  loss_pct: number;
  status_code: string;
  min_ms: number;
  mean_ms: number;
  p50_ms?: number;
  max_ms: number;
  p95_ms: number;
  stddev_ms: number;
  tcp_connect_ms?: number;
  tls_handshake_ms?: number;
  relay_queue_ms?: number;
  raw_samples_ms?: number[];
  hist_buckets?: number[];
}

export interface SmokePingLineItem {
  key: string;
  label: string;
  protocol: string;
  family: string;
  /** 可选结构化源/目标元信息，供叠加图与直方图生成零冗余智能图例 */
  sourceHostId?: string;
  sourceHostName?: string;
  sourceIATA?: string;
  targetName?: string;
  targetIATA?: string;
  routeMode?: string;
  relayHostName?: string;
  /** 跨源对比模式下自动分配的源节点专属区分色（有值且跨源时卡片展示源标识胶囊） */
  sourceAccentColor?: string;
  /** 是否处于跨源对比上下文（为 true 时自动补充源色标、地区 IATA 等区分信息） */
  crossSourceMode?: boolean;
  /** 完整路由路径（如 "NTT → Arelion → 4837"），用于标签提示 */
  routePath?: string;
  /** 与四网矩阵一致的线路标注（如 "Arelion-4837"） */
  routeLabel?: string;
  /** 线路等级（premium | direct | transit | normal） */
  routeTier?: string;
  /** 路由详情 tooltip */
  routeDetail?: string;
  /** 可选点击回调（管理端点击图表头部路由胶囊可直接打开逐跳追踪面板） */
  onOpenRouteTrace?: () => void;
  /** 是否处于跨源临时固定状态（国内四网） */
  pinned?: boolean;
  /** 点击图钉按钮切换临时固定状态（提供此回调时展示图钉按钮） */
  onTogglePin?: () => void;
  /** 点击关闭按钮移除当前已选/已固定延迟图（提供此回调时展示 ✕ 按钮） */
  onRemove?: () => void;
  /** 可选：后端权威异常区段（来自 ?include_meta=1，无异常时留空零渲染开销） */
  incidents?: LinkIncidentItem[];
  /** 可选：该链路告警视觉已被抑制（保留曲线与客观数值，不做红色异常提示） */
  suppressAlertVisual?: boolean;
  /** 可选：后端 24h 去污染稳健基线 P50（ms） */
  baselineP50Ms?: number;
  /** 可选：后端 24h 稳健基线 MAD（ms，单线图渲染极浅 P50±3·MAD 参考带） */
  baselineMadMs?: number;
  liveRoundBudget?: number;
  samples: SmokePingSeriesSample[];
}

/** 基于已升序排列的非负有限数值数组计算削峰上限与超限数量（O(log n) 二分统计，零拷贝零重排） */
function computePeakClipCapFromSorted(
  sorted: number[],
  clipLevel: number
): { capMs: number | null; clippedCount: number; naturalMax: number; naturalMin: number } {
  const len = sorted.length;
  if (len === 0) {
    return { capMs: null, clippedCount: 0, naturalMax: 0, naturalMin: 0 };
  }
  const naturalMin = sorted[0];
  const naturalMax = sorted[len - 1];
  if (clipLevel <= 0 || len < 4 || naturalMax <= naturalMin) {
    return { capMs: null, clippedCount: 0, naturalMax, naturalMin };
  }
  // 非线性映射：0% -> P100, 30% -> ~P95, 60% -> ~P87, 100% -> P72，低档精细去极端毛刺，高档聚焦平稳基线
  const t = Math.min(1, Math.max(0, clipLevel / 100));
  const quantile = Math.max(0.70, 1 - Math.pow(t, 1.35) * 0.28);
  const qIdx = Math.min(len - 1, Math.max(0, Math.floor((len - 1) * quantile)));
  const p50 = sorted[Math.floor(len * 0.5)];
  const rawCap = sorted[qIdx];
  const spreadPad = Math.max(0.5, (rawCap - naturalMin) * 0.08);
  const floorCap = Math.max(naturalMin + 1, p50 * 1.04);
  const capMs = Math.min(naturalMax, Math.ceil(Math.max(floorCap, rawCap + spreadPad) * 10) / 10);
  // 二分查找首个严格大于 capMs 的下标
  let lo = 0;
  let hi = len;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (sorted[mid] <= capMs) lo = mid + 1;
    else hi = mid;
  }
  return { capMs, clippedCount: len - lo, naturalMax, naturalMin };
}

/** 根据 0~100 的削峰滑块值，按非线性高分位曲线计算削峰上限（ms）及被削尖峰数 */
export function computePeakClipCap(
  values: number[],
  clipLevel: number
): { capMs: number | null; clippedCount: number; naturalMax: number; naturalMin: number } {
  // 零削峰 O(n) 快速路径：单遍扫描 min/max，跳过过滤拷贝与全排序（18 万点 ~45ms → ~1ms）
  if (clipLevel <= 0) {
    let min = Infinity;
    let max = -Infinity;
    let found = false;
    for (let i = 0; i < values.length; i++) {
      const v = values[i];
      if (typeof v === 'number' && Number.isFinite(v) && v >= 0) {
        if (v < min) min = v;
        if (v > max) max = v;
        found = true;
      }
    }
    return found
      ? { capMs: null, clippedCount: 0, naturalMax: max, naturalMin: min }
      : { capMs: null, clippedCount: 0, naturalMax: 0, naturalMin: 0 };
  }
  const valid: number[] = [];
  for (let i = 0; i < values.length; i++) {
    const v = values[i];
    if (typeof v === 'number' && Number.isFinite(v) && v >= 0) {
      valid.push(v);
    }
  }
  if (valid.length === 0) {
    return { capMs: null, clippedCount: 0, naturalMax: 0, naturalMin: 0 };
  }
  valid.sort((a, b) => a - b);
  return computePeakClipCapFromSorted(valid, clipLevel);
}

export interface PeakClipSliderProps {
  value: number;
  onChange: (next: number) => void;
  capMs?: number | null;
  clippedCount?: number;
  compact?: boolean;
}

export const PeakClipSlider: React.FC<PeakClipSliderProps> = ({
  value,
  onChange,
  capMs,
  clippedCount = 0,
  compact = false,
}) => {
  const light = useIsLightMode();
  const [draft, setDraft] = useState<number>(value);
  const rafRef = useRef<number | null>(null);
  const latestValRef = useRef<number>(value);
  const onChangeRef = useRef(onChange);
  onChangeRef.current = onChange;

  useEffect(() => {
    setDraft(value);
    latestValRef.current = value;
  }, [value]);

  useEffect(() => {
    return () => {
      if (rafRef.current !== null) {
        window.cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }
    };
  }, []);

  const handleSliderChange = useCallback((next: number) => {
    setDraft(next);
    latestValRef.current = next;
    if (typeof window === 'undefined' || typeof window.requestAnimationFrame !== 'function') {
      onChangeRef.current(next);
      return;
    }
    if (rafRef.current === null) {
      rafRef.current = window.requestAnimationFrame(() => {
        rafRef.current = null;
        onChangeRef.current(latestValRef.current);
      });
    }
  }, []);

  const handleReset = useCallback(() => {
    if (rafRef.current !== null) {
      window.cancelAnimationFrame(rafRef.current);
      rafRef.current = null;
    }
    setDraft(0);
    latestValRef.current = 0;
    onChangeRef.current(0);
  }, []);

  return (
    <div className={`inline-flex items-center gap-2 ${compact ? 'text-[11px]' : 'text-xs'} select-none`}>
      <span className="inline-flex items-center gap-1 text-[var(--hm-muted)] whitespace-nowrap shrink-0">
        <SlidersHorizontal className="w-3.5 h-3.5 text-hm-accent shrink-0" />
        <span>削峰</span>
      </span>
      <div
        className="w-24 sm:w-28 shrink-0 flex items-center"
        title="拖动滑动削峰，裁剪偶发高延迟尖峰以凸显常规趋势（Tooltip 仍显示真实原值）"
      >
        <RangeSlider
          value={draft}
          onChange={handleSliderChange}
          min={0}
          max={100}
          step={2}
          size="sm"
          label=""
          aria-label="手动削峰上限"
          showValue={false}
          theme={light ? 'light' : 'dark'}
        />
      </div>
      <span className="font-mono text-[11px] whitespace-nowrap shrink-0 tabular-nums">
        {draft <= 0 ? (
          <span className="text-[var(--hm-muted)]">原貌</span>
        ) : capMs !== null && capMs !== undefined ? (
          <span className="text-hm-accent font-medium">
            ≤ {capMs.toFixed(capMs < 20 ? 1 : 0)}ms
            {clippedCount > 0 ? (
              <span className="text-hm-warn ml-1">(-{clippedCount}峰)</span>
            ) : (
              ''
            )}
          </span>
        ) : (
          <span className="text-hm-accent font-medium">{draft}%</span>
        )}
      </span>
      {draft > 0 && (
        <GlassButton
          size="sm"
          icon={<RotateCcw />}
          iconPosition="start"
          onClick={handleReset}
          className="!px-2.5 text-[11px]"
          title="恢复不削峰原貌"
        >
          重置
        </GlassButton>
      )}
    </div>
  );
};

function fmtClockFast(d: Date, withSeconds: boolean): string {
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  if (!withSeconds) return `${hh}:${mm}`;
  return `${hh}:${mm}:${String(d.getSeconds()).padStart(2, '0')}`;
}

function medianOf(vals: number[]): number {
  if (vals.length === 0) return 0;
  const s = vals.slice().sort((a, b) => a - b);
  const mid = Math.floor(s.length / 2);
  return s.length % 2 === 1 ? s[mid] : (s[mid - 1] + s[mid]) / 2;
}

function useIsLightMode(): boolean {
  return !useIsDarkTheme();
}

interface ParsedPoint {
  ts: number;
  valid: boolean;
  unavail: boolean;
  loss: number;
  minMs: number | null;
  maxMs: number | null;
  meanMs: number | null;
  medMs: number | null;
  p95Ms: number | null;
  stdMs: number;
  lowBand: number | null;
  highBand: number | null;
  rawAll: number[];
  rawOk: number[];
  sent: number;
  ok: number;
  ip: string;
  status: string;
  tcpConnectMs: number;
  tlsHandshakeMs: number;
  relayQueueMs: number;
}

/** 生成 stepBefore 闭合多边形顶点（完全消除分段多边形之间的白色竖缝） */
function buildStepBeforeBandPolygon(
  seg: ParsedPoint[],
  api: any,
  getUpper: (p: ParsedPoint) => number,
  getLower: (p: ParsedPoint) => number
): number[][] {
  if (seg.length === 0) return [];
  const top: number[][] = [];
  const bottom: number[][] = [];

  for (let i = 0; i < seg.length; i++) {
    const p = seg[i];
    const upper = api.coord([p.ts, getUpper(p)]);
    const lower = api.coord([p.ts, getLower(p)]);
    if (i > 0) {
      const prev = seg[i - 1];
      const prevX = api.coord([prev.ts, getUpper(prev)])[0];
      // stepBefore：在 prevX 处先垂直跳变到当前值，再水平延伸到当前 x
      top.push([prevX, upper[1]]);
      bottom.push([prevX, lower[1]]);
    }
    top.push([upper[0], upper[1]]);
    bottom.push([lower[0], lower[1]]);
  }
  bottom.reverse();
  return [...top, ...bottom];
}

interface PreparedSmokePingData {
  points: ParsedPoint[];
  validSegments: ParsedPoint[][];
  failureSpans: Array<{ startTs: number; endTs: number; color: string }>;
  allOkRaw: number[];
  sortedOk: number[];
  stepMs: number;
  maxGapMs: number;
  sentSum: number;
  okSum: number;
  overallLoss: number;
  overallMean: number;
  overallP50: number;
  overallP95: number;
  minVal: number;
  maxVal: number;
}

/**
 * 按丢包率色阶分组构建同色散点系列（60fps large 批量加速渲染）：
 * - 严格按丢包严重度从低到高排序输出，确保高丢包点叠绘在正常绿点之上不被遮挡；
 * - 每个系列使用固定单一 itemStyle.color 与 opacity，启用 large + progressive 流畅渲染 24,000 点。
 */
function buildColorBucketedScatterSeries(
  samples: ReadonlyArray<LatencyScatterSample>,
  light: boolean,
  fullscreen: boolean,
  compact: boolean
): any[] {
  const n = samples.length;
  if (n === 0) return [];

  let symbolSize: number;
  let opacity: number;
  if (fullscreen) {
    if (n > 10000) {
      symbolSize = 2.2;
      opacity = light ? 0.45 : 0.52;
    } else if (n >= 5000) {
      symbolSize = 2.5;
      opacity = light ? 0.52 : 0.58;
    } else {
      symbolSize = 2.9;
      opacity = light ? 0.58 : 0.64;
    }
  } else {
    symbolSize = compact ? 2.6 : n > 3500 ? 2.8 : 3.2;
    opacity = light ? 0.56 : 0.64;
  }

  const orderedColors: string[] = [
    '#9CA3AF',
    ...LOSS_COLOR_STOPS.map((st) => (light && st.lightColor ? st.lightColor : st.color)),
  ];
  const bucketMap = new Map<string, Array<[number, number]>>();
  for (let i = 0; i < n; i++) {
    const s = samples[i];
    const col = lossRateColor(s.loss, light);
    let arr = bucketMap.get(col);
    if (!arr) {
      arr = [];
      bucketMap.set(col, arr);
    }
    arr.push([s.ts, s.rtt]);
  }

  const series: any[] = [];
  const emitted = new Set<string>();
  const pushBucket = (col: string, coords: Array<[number, number]>) => {
    if (coords.length === 0) return;
    emitted.add(col);
    series.push({
      id: `latency_scatter_${series.length}`,
      name: `LatencyScatter_${series.length}`,
      type: 'scatter',
      xAxisIndex: 0,
      yAxisIndex: 0,
      silent: true,
      z: 4,
      large: true,
      largeThreshold: 2000,
      progressive: 4000,
      progressiveThreshold: 5000,
      symbolSize,
      itemStyle: {
        color: col,
        opacity,
      },
      data: coords,
    });
  };

  for (const col of orderedColors) {
    const coords = bucketMap.get(col);
    if (coords) pushBucket(col, coords);
  }
  for (const [col, coords] of bucketMap.entries()) {
    if (!emitted.has(col)) pushBucket(col, coords);
  }
  return series;
}

interface BuildSmokePingOptionParams {
  itemLabel: string;
  routeMode?: string;
  prepared: PreparedSmokePingData;
  liveRoundBudget?: number;
  scatterSamples: ReadonlyArray<LatencyScatterSample>;
  fromMs?: number;
  toMs?: number;
  light: boolean;
  compact: boolean;
  fullscreen: boolean;
  mobile: boolean;
  touchZoom: boolean;
  enableFullscreenZoom: boolean;
  sharedYBounds: { min: number; max: number } | null;
  cap: number | null;
  scatterClipRange?: ScatterClipRange | null;
  displayMode: SmokePingDisplayMode;
  incidents?: ReadonlyArray<ChartIncidentAnnotation>;
  suppressAlertVisual?: boolean;
  baselineP50Ms?: number;
  baselineMadMs?: number;
}

function buildSmokePingOption({
  itemLabel,
  routeMode,
  prepared,
  liveRoundBudget,
  scatterSamples,
  fromMs,
  toMs,
  light,
  compact,
  fullscreen,
  mobile,
  touchZoom,
  enableFullscreenZoom,
  sharedYBounds,
  cap,
  scatterClipRange = null,
  displayMode,
  incidents,
  suppressAlertVisual,
  baselineP50Ms,
  baselineMadMs,
}: BuildSmokePingOptionParams) {
  const pts = prepared.points;
  const isScatter = displayMode === 'scatter';
  const activeScatterClip = isScatter ? normalizeScatterClipRange(scatterClipRange) : null;
  const scatterYBounds = activeScatterClip
    ? computeScatterClippedYBounds(scatterSamples, activeScatterClip)
    : null;
  const clampY = (v: number): number => {
    if (scatterYBounds) {
      return Math.max(scatterYBounds.min, Math.min(scatterYBounds.max, v));
    }
    return cap !== null && v > cap ? cap : v;
  };

  const spanMs =
    fromMs && toMs && toMs > fromMs
      ? toMs - fromMs
      : pts.length >= 2
        ? pts[pts.length - 1].ts - pts[0].ts
        : 3600 * 1000;

  // 轻量精细原始单次采样微点（仅烟雾图模式绘制；按最终绘制微点总数均匀抽样，避免 450 轮×10 包膨胀至数千点）
  const rawDots: Array<[number, number]> = [];
  if (!isScatter && liveRoundBudget) {
    const dots = sampleLiveLatencyDots(pts, liveRoundBudget, fullscreen ? 1600 : 450, cap, null, true);
    for (const dot of dots.samples) rawDots.push([dot.ts, dot.rtt]);
  } else if (!isScatter) {
    const rawDotLimit = fullscreen ? 1600 : 450;
    let totalEligible = 0;
    for (let i = 0; i < pts.length; i++) {
      const p = pts[i];
      if (!p.valid || p.rawOk.length === 0) continue;
      if (cap === null) {
        totalEligible += p.rawOk.length;
      } else {
        for (let j = 0; j < p.rawOk.length; j++) {
          if (p.rawOk[j] <= cap) totalEligible++;
        }
      }
    }
    const step = totalEligible > rawDotLimit ? totalEligible / rawDotLimit : 1;
    let seen = 0;
    let nextPick = 0;
    for (let i = 0; i < pts.length; i++) {
      const p = pts[i];
      if (!p.valid || p.rawOk.length === 0) continue;
      for (let j = 0; j < p.rawOk.length; j++) {
        const rtt = p.rawOk[j];
        if (cap !== null && rtt > cap) continue;
        if (seen >= nextPick) {
          rawDots.push([p.ts, Math.round(rtt * 100) / 100]);
          nextPick += step;
          if (rawDots.length >= rawDotLimit) break;
        }
        seen++;
      }
      if (rawDots.length >= rawDotLimit) break;
    }
  }

  const smokeFillOuter = light ? 'rgba(156, 163, 175, 0.28)' : 'rgba(156, 163, 175, 0.28)';
  const smokeFillInner = light ? 'rgba(71, 85, 105, 0.32)' : 'rgba(71, 85, 105, 0.48)';
  const rawDotColor = fullscreen
    ? light
      ? 'rgba(71, 85, 105, 0.34)'
      : 'rgba(203, 213, 225, 0.34)'
    : light
      ? 'rgba(100, 116, 139, 0.30)'
      : 'rgba(203, 213, 225, 0.28)';

  const xAxisMin = fromMs ?? (pts.length > 0 ? pts[0].ts : undefined);
  const xAxisMax = toMs ?? (pts.length > 0 ? pts[pts.length - 1].ts : undefined);

  const effectiveBaselineP50 =
    scatterYBounds &&
    typeof baselineP50Ms === 'number' &&
    (baselineP50Ms < scatterYBounds.min || baselineP50Ms > scatterYBounds.max)
      ? undefined
      : baselineP50Ms;
  const gridRight = baselineAxisGutter(effectiveBaselineP50, cap, fullscreen ? (mobile ? 12 : 20) : (mobile ? 8 : 12));
  const effectiveBaselineMad = effectiveBaselineP50 !== undefined ? baselineMadMs : undefined;

  const incidentOverlay = buildIncidentAnnotationSeries({
    incidents,
    baselineP50Ms: effectiveBaselineP50,
    baselineMadMs: effectiveBaselineMad,
    showBaselineBand: true,
    xAxisMin,
    xAxisMax,
    spanMs,
    cap: scatterYBounds ? scatterYBounds.max : cap,
    light,
    mergeOverlapping: false,
    xAxisIndex: 0,
    yAxisIndex: 0,
  });
  const hasIncidentVisual = incidentOverlay.visibleSpans.length > 0;

  const timeFormatter = (val: number) => {
    const d = new Date(val);
    if (spanMs >= 24 * 3600 * 1000) {
      return `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${fmtClockFast(d, false)}`;
    }
    return fmtClockFast(d, spanMs <= (fullscreen ? 45 : 20) * 60 * 1000);
  };

  const tooltipBg = light ? 'rgba(255, 255, 255, 0.95)' : 'rgba(15, 20, 32, 0.94)';
  const tooltipBorder = light ? 'rgba(15, 23, 42, 0.12)' : 'rgba(255, 255, 255, 0.14)';
  const tooltipDivider = light ? 'rgba(15, 23, 42, 0.08)' : 'rgba(255, 255, 255, 0.10)';
  const tooltipText = light ? '#0f172a' : '#f8fafc';
  const tooltipMuted = light ? '#475569' : '#94a3b8';
  const pointerLabelBg = light ? 'rgba(15, 23, 42, 0.88)' : 'rgba(30, 41, 59, 0.92)';
  const tooltipGlassCss = light
    ? 'border-radius:11px;box-shadow:0 6px 18px -6px rgba(15,23,42,0.14),0 1px 2px rgba(15,23,42,0.06);pointer-events:none;'
    : 'border-radius:11px;box-shadow:0 8px 22px -6px rgba(0,0,0,0.48),0 1px 2px rgba(0,0,0,0.28);pointer-events:none;';

  const resolvedYMax = scatterYBounds
    ? scatterYBounds.max
    : sharedYBounds
      ? cap !== null
        ? Math.min(sharedYBounds.max, cap)
        : sharedYBounds.max
      : cap !== null
        ? cap
        : (v: { min: number; max: number }) => {
            const pad = Math.max(1, (v.max - v.min) * 0.12);
            return Math.ceil((v.max + pad) * 10) / 10;
          };

  return {
    backgroundColor: 'transparent',
    animation: false,
    animationDurationUpdate: 0,
    axisPointer: {
      link: [{ xAxisIndex: 'all' }],
      lineStyle: {
        color: light ? 'rgba(15,23,42,0.22)' : 'rgba(148,163,184,0.3)',
        width: 1,
        type: 'dashed',
      },
    },
    tooltip: {
      trigger: 'axis',
      backgroundColor: tooltipBg,
      borderColor: tooltipBorder,
      borderWidth: 1,
      padding: [6, 9],
      extraCssText: `${tooltipGlassCss}max-width:${fullscreen ? 256 : 212}px;white-space:normal;`,
      textStyle: { color: tooltipText, fontSize: 10, lineHeight: 14 },
      ...(fullscreen
        ? {
            axisPointer: {
              type: 'cross',
              lineStyle: {
                color: light ? 'rgba(15,23,42,0.28)' : 'rgba(148,163,184,0.38)',
                width: 1,
                type: 'dashed',
              },
              crossStyle: {
                color: light ? 'rgba(15,23,42,0.26)' : 'rgba(148,163,184,0.34)',
                width: 1,
                type: 'dashed',
              },
              label: {
                backgroundColor: pointerLabelBg,
                color: '#f8fafc',
                fontSize: 10,
              },
            },
          }
        : {}),
      formatter: (params: any) => {
        const arr = Array.isArray(params) ? params : [params];
        const first = arr.find((x: any) => x?.data && typeof x.data === 'object' && x.data._idx !== undefined);
        if (!first) return '';
        const p = pts[first.data._idx];
        if (!p) return '';
        const d = new Date(p.ts);
        const timeStr = fullscreen
          ? `${String(d.getMonth() + 1).padStart(2, '0')}/${String(d.getDate()).padStart(2, '0')} ${fmtClockFast(d, true)}`
          : fmtClockFast(d, true);
        const rawLc = lossRateColor(p.loss, light);
        const lc = suppressAlertVisual && p.loss > 50 ? tooltipMuted : rawLc;
        const lossStr = p.unavail ? '不可用' : `${p.loss.toFixed(1)}% (${p.ok}/${p.sent})`;
        const maxRawShow = fullscreen ? 12 : 6;
        const rawSlice = p.rawAll.slice(0, maxRawShow);
        const rawExtra = p.rawAll.length > maxRawShow ? ` +${p.rawAll.length - maxRawShow}` : '';
        const dropMarkColor = suppressAlertVisual ? tooltipMuted : '#f43f5e';
        const rawPreview =
          rawSlice.length > 0
            ? rawSlice
                .map((v) => (v < 0 ? `<span style="color:${dropMarkColor}">×</span>` : v.toFixed(1)))
                .join(' · ') + (rawExtra ? `<span style="color:${tooltipMuted}">${rawExtra}</span>` : '')
            : '';
        const isClipped = cap !== null && ((p.maxMs !== null && p.maxMs > cap) || (p.meanMs !== null && p.meanMs > cap));
        const tlsBreakdown = formatTLSTooltipBreakdown(
          p.tcpConnectMs,
          p.tlsHandshakeMs,
          p.relayQueueMs,
          routeMode
        );
        const tlsBreakdownLabel =
          routeMode === 'relay' && p.relayQueueMs >= 0 ? '建连/排队' : '建连';
        const fmtShort = (v: number) => (v >= 1000 ? `${(v / 1000).toFixed(2)}s` : `${v.toFixed(1)}ms`);
        const hitIncident = incidentOverlay.visibleSpans.find(
          (sp) => p.ts >= sp.clippedStart && p.ts <= sp.clippedEnd
        );
        const hitIncidentMeta = hitIncident ? healthStateMeta(hitIncident.state) : null;
        const hitIncidentColor = hitIncident
          ? hitIncident.color || healthStateColor(hitIncident.state, light)
          : '';
        return [
          `<div style="min-width:${fullscreen ? 196 : 168}px;font-variant-numeric:tabular-nums">`,
          `<div style="display:flex;align-items:center;justify-content:space-between;gap:6px;margin-bottom:2px">`,
          `<span style="font-size:10px;font-weight:600;color:${tooltipText};font-family:var(--hm-font-mono,monospace)">${escapeHtml(timeStr)}</span>`,
          `<span style="display:inline-flex;align-items:center;gap:4px;font-size:10px;font-weight:700;color:${lc}">${lossStr}${isClipped ? `<span style="font-size:9px;padding:0 3px;border-radius:3px;background:rgba(245,158,11,0.2);color:#d97706">削峰</span>` : ''}</span>`,
          `</div>`,
          ...(hitIncident && hitIncidentMeta
            ? [
                `<div style="display:inline-flex;align-items:center;gap:4px;font-size:9.5px;font-weight:600;color:${hitIncidentColor};margin-bottom:2px">`,
                `<span style="width:5px;height:5px;border-radius:99px;background:${hitIncidentColor};display:inline-block"></span>`,
                `<span>${escapeHtml(hitIncidentMeta.label)} · 始于 ${escapeHtml(fmtOnsetLabel(hitIncident.origStartMs, spanMs))}</span>`,
                `</div>`,
              ]
            : []),
          ...(fullscreen && p.ip
            ? [`<div style="font-size:9px;color:${tooltipMuted};font-family:var(--hm-font-mono,monospace);margin-bottom:3px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${escapeHtml(itemLabel)} · ${escapeHtml(p.ip)}</div>`]
            : []),
          `<div style="display:grid;grid-template-columns:auto 1fr;gap:1px 10px;font-size:10px;line-height:1.4">`,
          `<span style="color:${tooltipMuted}">P50</span><span style="text-align:right;font-weight:600;color:${tooltipText}">${p.medMs !== null ? fmtShort(p.medMs) : p.meanMs !== null ? fmtShort(p.meanMs) : '超时'}</span>`,
          `<span style="color:${tooltipMuted}">Min~Max</span><span style="text-align:right;font-weight:500;color:${tooltipText}">${p.minMs !== null && p.maxMs !== null ? `${fmtShort(p.minMs)}~${fmtShort(p.maxMs)}` : '—'}</span>`,
          `<span style="color:${tooltipMuted}">P95 / ±</span><span style="text-align:right;font-weight:500;color:${tooltipText}">${p.p95Ms !== null ? `${fmtShort(p.p95Ms)} / ±${fmtShort(p.stdMs)}` : '—'}</span>`,
          ...(tlsBreakdown
            ? [`<span style="color:${tooltipMuted}">${tlsBreakdownLabel}</span><span style="text-align:right;font-weight:500;color:${tooltipText}">${escapeHtml(tlsBreakdown)}</span>`]
            : []),
          `</div>`,
          ...(rawPreview
            ? [
                `<div style="margin-top:3px;padding-top:3px;border-top:1px solid ${tooltipDivider};font-size:9px;line-height:1.35;color:${tooltipMuted};word-break:break-word">`,
                `ms: <span style="color:${tooltipText};font-family:var(--hm-font-mono,monospace)">${rawPreview}</span>`,
                `</div>`,
              ]
            : []),
          `</div>`,
        ].join('');
      },
    },
    grid: fullscreen
      ? enableFullscreenZoom
        ? [
            { left: mobile ? 44 : 62, right: gridRight, top: hasIncidentVisual ? 20 : 16, bottom: mobile ? 80 : 72 },
            { left: mobile ? 44 : 62, right: gridRight, height: 9, bottom: mobile ? 58 : 50 },
          ]
        : [
            { left: mobile ? 44 : 62, right: gridRight, top: hasIncidentVisual ? 22 : 18, bottom: 52 },
            { left: mobile ? 44 : 62, right: gridRight, height: 9, bottom: 30 },
          ]
      : [
          { left: mobile ? 40 : 52, right: gridRight, top: hasIncidentVisual ? 16 : 12, bottom: 42 },
          { left: mobile ? 40 : 52, right: gridRight, height: 7, bottom: 25 },
        ],
    ...(fullscreen && enableFullscreenZoom
      ? {
          dataZoom: [
            {
              type: 'inside',
              xAxisIndex: [0, 1],
              filterMode: 'none',
              // PC 桌面端保留鼠标滚轮缩放，禁用绘图区拖拽平移以免与左键拖拽框选冲突
              ...(touchZoom ? {} : { moveOnMouseMove: false, moveOnMouseWheel: false }),
            },
            {
              type: 'slider',
              xAxisIndex: [0, 1],
              height: mobile ? 22 : 16,
              bottom: 6,
              brushSelect: false,
              filterMode: 'none',
              borderColor: light ? 'rgba(15,23,42,0.14)' : 'rgba(148,163,184,0.22)',
              backgroundColor: light ? 'rgba(15,23,42,0.03)' : 'rgba(15,23,42,0.45)',
              fillerColor: light ? 'rgba(2,132,199,0.18)' : 'rgba(56,189,248,0.20)',
              handleSize: mobile ? '100%' : '115%',
              handleStyle: {
                color: light ? '#0284c7' : '#38bdf8',
                borderColor: light ? '#0284c7' : '#38bdf8',
              },
              moveHandleSize: mobile ? 6 : 4,
              dataBackground: {
                lineStyle: { color: light ? 'rgba(2,132,199,0.26)' : 'rgba(56,189,248,0.28)' },
                areaStyle: { color: light ? 'rgba(2,132,199,0.07)' : 'rgba(56,189,248,0.08)' },
              },
              selectedDataBackground: {
                lineStyle: { color: light ? '#0284c7' : '#38bdf8' },
                areaStyle: { color: light ? 'rgba(2,132,199,0.16)' : 'rgba(56,189,248,0.18)' },
              },
              textStyle: { color: light ? '#334155' : '#94a3b8', fontSize: 10 },
            },
          ],
        }
      : {}),
    xAxis: [
      {
        type: 'time',
        gridIndex: 0,
        min: xAxisMin,
        max: xAxisMax,
        ...(fullscreen ? { splitNumber: 12, axisPointer: { label: { show: false } } } : {}),
        axisLabel: { show: false },
        axisLine: { show: false },
        axisTick: { show: false },
        splitLine: {
          show: true,
          lineStyle: { color: light ? 'rgba(15,23,42,0.045)' : 'rgba(148,163,184,0.05)' },
        },
      },
      {
        type: 'time',
        gridIndex: 1,
        min: xAxisMin,
        max: xAxisMax,
        ...(fullscreen
          ? {
              splitNumber: 12,
              axisPointer: {
                label: {
                  show: true,
                  backgroundColor: pointerLabelBg,
                  color: '#f8fafc',
                  fontSize: 10,
                  formatter: (p: any) =>
                    typeof p?.value === 'number' && Number.isFinite(p.value) ? timeFormatter(p.value) : '',
                },
              },
            }
          : {}),
        axisLabel: { color: '#64748b', fontSize: fullscreen ? 11 : 10, margin: 7, formatter: timeFormatter },
        axisLine: { lineStyle: { color: light ? 'rgba(15,23,42,0.10)' : 'rgba(148,163,184,0.12)' } },
        axisTick: { show: false },
        splitLine: { show: false },
      },
    ],
    yAxis: [
      {
        type: 'value',
        gridIndex: 0,
        scale: !scatterYBounds && !sharedYBounds && cap === null,
        min: scatterYBounds
          ? scatterYBounds.min
          : sharedYBounds
            ? sharedYBounds.min
            : (v: { min: number; max: number }) => {
              const upper = cap !== null ? Math.min(v.max, cap) : v.max;
              let baseMin = v.min;
              if (
                typeof baselineP50Ms === 'number' &&
                Number.isFinite(baselineP50Ms) &&
                baselineP50Ms > 0 &&
                baselineP50Ms < baseMin &&
                (cap === null || baselineP50Ms <= cap) &&
                upper / baselineP50Ms <= 8
              ) {
                baseMin = baselineP50Ms;
              }
              const pad = Math.max(1, (upper - baseMin) * 0.12);
              return Math.max(0, Math.floor((baseMin - pad) * 10) / 10);
            },
        max: resolvedYMax,
        ...(fullscreen
          ? {
              splitNumber: 10,
              minorTick: { show: true, splitNumber: 2, length: 3 },
              minorSplitLine: {
                show: true,
                lineStyle: { color: light ? 'rgba(15,23,42,0.032)' : 'rgba(148,163,184,0.035)' },
              },
              axisPointer: {
                show: true,
                lineStyle: {
                  color: light ? 'rgba(15,23,42,0.26)' : 'rgba(148,163,184,0.34)',
                  width: 1,
                  type: 'dashed',
                },
                label: {
                  show: true,
                  backgroundColor: pointerLabelBg,
                  color: '#f8fafc',
                  fontSize: 10,
                  padding: [3, 6],
                  formatter: (p: any) =>
                    typeof p?.value === 'number' && Number.isFinite(p.value)
                      ? `${p.value.toFixed(p.value < 20 ? 2 : 1)} ms`
                      : '',
                },
              },
            }
          : {}),
        axisLabel: {
          color: '#64748b',
          fontSize: fullscreen ? 11 : 10,
          formatter: mobile ? '{value}' : '{value} ms',
        },
        splitLine: { lineStyle: { color: light ? 'rgba(15,23,42,0.065)' : 'rgba(148,163,184,0.085)' } },
      },
      {
        type: 'value',
        gridIndex: 1,
        min: 0,
        max: 1,
        show: false,
        ...(fullscreen ? { axisPointer: { show: false } } : {}),
      },
    ],
    series: [
      ...(incidentOverlay.backdropSeries ? [incidentOverlay.backdropSeries] : []),
      ...(isScatter
        ? buildColorBucketedScatterSeries(scatterSamples, light, fullscreen, compact)
        : [
            // 1. 整段无缝闭合烟雾带（外层 Min~Max 浅灰 + 内层 Mean±σ 深灰，削峰时在顶边精准裁剪防溢出）
            {
              id: 'smoke_band',
              name: 'SmokeBand',
              type: 'custom',
              clip: true,
              xAxisIndex: 0,
              yAxisIndex: 0,
              silent: true,
              z: 2,
              data: prepared.validSegments.map((seg, idx) => [seg[0].ts, clampY(seg[0].meanMs ?? 0), idx]),
              renderItem: (params: any, api: any) => {
                const seg = prepared.validSegments[params.dataIndex];
                if (!seg || seg.length === 0) return null;
                const children: any[] = [];

                if (seg.length === 1) {
                  const p = seg[0];
                  const x = api.coord([p.ts, clampY(p.minMs!)])[0];
                  const yMin = api.coord([p.ts, clampY(p.minMs!)])[1];
                  const yMax = api.coord([p.ts, clampY(p.maxMs!)])[1];
                  const yLo = api.coord([p.ts, clampY(p.lowBand ?? p.minMs!)])[1];
                  const yHi = api.coord([p.ts, clampY(p.highBand ?? p.maxMs!)])[1];
                  children.push({
                    type: 'line',
                    shape: { x1: x, y1: yMax, x2: x, y2: yMin },
                    style: { stroke: smokeFillOuter, lineWidth: 2 },
                  });
                  children.push({
                    type: 'line',
                    shape: { x1: x, y1: yHi, x2: x, y2: yLo },
                    style: { stroke: smokeFillInner, lineWidth: 2 },
                  });
                  return { type: 'group', children };
                }

                const outerPoly = buildStepBeforeBandPolygon(
                  seg,
                  api,
                  (p) => clampY(p.maxMs!),
                  (p) => clampY(p.minMs!)
                );
                const innerPoly = buildStepBeforeBandPolygon(
                  seg,
                  api,
                  (p) => clampY(p.highBand ?? p.maxMs!),
                  (p) => clampY(p.lowBand ?? p.minMs!)
                );
                children.push({
                  type: 'polygon',
                  shape: { points: outerPoly },
                  style: { fill: smokeFillOuter },
                });
                children.push({
                  type: 'polygon',
                  shape: { points: innerPoly },
                  style: { fill: smokeFillInner },
                });
                return { type: 'group', children };
              },
            },
            // 2. 极纤细原始采样微点
            {
              id: 'raw_samples',
              name: 'RawSamples',
              type: 'scatter',
              xAxisIndex: 0,
              yAxisIndex: 0,
              silent: true,
              z: 3,
              large: true,
              largeThreshold: 2000,
              progressive: 0,
              symbolSize: fullscreen ? 2.2 : compact ? 1.8 : 2,
              itemStyle: { color: rawDotColor },
              data: rawDots,
            },
            // 3. 精细按 10 级丢包率变色 Mean RTT 主线
            {
              id: 'loss_mean_line',
              name: 'LossColoredMeanLine',
              type: 'custom',
              clip: true,
              xAxisIndex: 0,
              yAxisIndex: 0,
              silent: true,
              z: 5,
              data: prepared.validSegments.map((seg, idx) => [seg[0].ts, clampY(seg[0].medMs ?? seg[0].meanMs ?? 0), idx]),
              renderItem: (params: any, api: any) => {
                const seg = prepared.validSegments[params.dataIndex];
                if (!seg || seg.length === 0) return null;
                const children: any[] = [];
                const lw = fullscreen ? 1.45 : compact ? 1.15 : 1.25;

                if (seg.length === 1) {
                  const p = seg[0];
                  const c = api.coord([p.ts, clampY(p.medMs ?? p.meanMs!)]);
                  children.push({
                    type: 'circle',
                    shape: { cx: c[0], cy: c[1], r: fullscreen ? 1.8 : 1.5 },
                    style: { fill: lossRateColor(p.loss, light) },
                  });
                  return { type: 'group', children };
                }

                let runColor = lossRateColor(seg[0].loss, light);
                let runPts: number[][] = [api.coord([seg[0].ts, clampY(seg[0].medMs ?? seg[0].meanMs!)])];

                const flush = () => {
                  if (runPts.length >= 2) {
                    children.push({
                      type: 'polyline',
                      shape: { points: runPts },
                      style: {
                        stroke: runColor,
                        lineWidth: lw,
                        fill: 'none',
                        lineJoin: 'miter',
                        lineCap: 'butt',
                      },
                    });
                  }
                };

                for (let i = 1; i < seg.length; i++) {
                  const prev = seg[i - 1];
                  const cur = seg[i];
                  const pPrev = api.coord([prev.ts, clampY(prev.medMs ?? prev.meanMs!)]);
                  const pCur = api.coord([cur.ts, clampY(cur.medMs ?? cur.meanMs!)]);
                  const col = lossRateColor(cur.loss, light);
                  const corner = [pPrev[0], pCur[1]];
                  if (col === runColor) {
                    runPts.push(corner, pCur);
                  } else {
                    flush();
                    runColor = col;
                    runPts = [pPrev, corner, pCur];
                  }
                }
                flush();
                return { type: 'group', children };
              },
            },
          ]),
      // 4. 透明轴交互锚点系列（驱动 Tooltip 与精准十字线）
      {
        id: 'hover_anchor',
        name: itemLabel,
        type: 'line',
        xAxisIndex: 0,
        yAxisIndex: 0,
        z: 6,
        showSymbol: false,
        lineStyle: { opacity: 0 },
        itemStyle: { opacity: 0 },
        data: pts.map((p, idx) => ({
          value: [p.ts, (p.medMs ?? p.meanMs) !== null ? clampY((p.medMs ?? p.meanMs)!) : null],
          _idx: idx,
        })),
      },
      {
        id: 'range_max',
        name: '_rangeMax',
        type: 'line',
        xAxisIndex: 0,
        yAxisIndex: 0,
        silent: true,
        showSymbol: false,
        lineStyle: { opacity: 0 },
        tooltip: { show: false },
        data: pts.filter((p) => p.valid && p.maxMs !== null).map((p) => [p.ts, clampY(p.maxMs!)]),
      },
      {
        id: 'range_min',
        name: '_rangeMin',
        type: 'line',
        xAxisIndex: 0,
        yAxisIndex: 0,
        silent: true,
        showSymbol: false,
        lineStyle: { opacity: 0 },
        tooltip: { show: false },
        data: pts.filter((p) => p.valid && p.minMs !== null).map((p) => [p.ts, clampY(p.minMs!)]),
      },
      ...(incidentOverlay.topBarSeries ? [incidentOverlay.topBarSeries] : []),
      // 5. 底部无缝丢包率状态条（常规 7px，全屏 9px）
      {
        id: 'failure_timeline',
        name: 'FailureTimeline',
        type: 'custom',
        clip: true,
        xAxisIndex: 1,
        yAxisIndex: 1,
        silent: true,
        z: 4,
        data: prepared.failureSpans.map((sp, idx) => [sp.startTs, 0.5, idx]),
        renderItem: (params: any, api: any) => {
          const sp = prepared.failureSpans[params.dataIndex];
          if (!sp) return null;
          const s = api.coord([sp.startTs, 1]);
          const e = api.coord([sp.endTs, 0]);
          const width = Math.max(1.5, e[0] - s[0]);
          const barH = Math.max(fullscreen ? 7 : 5, e[1] - s[1]);
          return {
            type: 'rect',
            shape: { x: s[0], y: s[1], width, height: barH, r: 1 },
            style: { fill: sp.color, opacity: 0.92 },
          };
        },
      },
    ],
  };
}

function formatZoomSpanLabel(fromMs: number, toMs: number): string {
  const f = new Date(fromMs);
  const t = new Date(toMs);
  const p = (n: number) => String(n).padStart(2, '0');
  const sameDay =
    f.getFullYear() === t.getFullYear() &&
    f.getMonth() === t.getMonth() &&
    f.getDate() === t.getDate();
  if (sameDay) {
    return `${p(f.getHours())}:${p(f.getMinutes())}:${p(f.getSeconds())} ~ ${p(t.getHours())}:${p(t.getMinutes())}:${p(t.getSeconds())}`;
  }
  return `${p(f.getMonth() + 1)}-${p(f.getDate())} ${p(f.getHours())}:${p(f.getMinutes())} ~ ${p(t.getMonth() + 1)}-${p(t.getDate())} ${p(t.getHours())}:${p(t.getMinutes())}`;
}

const SmokePingLegend: React.FC<{ displayMode: SmokePingDisplayMode; light: boolean }> = ({
  displayMode,
  light,
}) => (
  <div className="hm-scroll-x md:overflow-visible flex md:flex-wrap items-center md:justify-between gap-2.5 md:gap-2 text-[10.5px] whitespace-nowrap md:whitespace-normal text-[var(--hm-muted)]">
    {displayMode === 'scatter' ? (
      <div className="flex items-center gap-2 shrink-0">
        <span className="inline-flex items-center gap-1.5">
          <span
            className={`w-2 h-2 rounded-full inline-block ring-1 ring-inset ${
              light ? 'ring-black/15' : 'ring-white/15'
            }`}
            style={{ backgroundColor: light ? '#16c60c' : '#26FF00' }}
          />{' '}
          延迟散点（按丢包着色）
        </span>
      </div>
    ) : (
      <div className="flex items-center gap-2.5 shrink-0">
        <span className="inline-flex items-center gap-1">
          <span
            className={`w-3 h-2 rounded-xs inline-block ring-1 ring-inset ${
              light ? 'bg-black/22 ring-black/15' : 'bg-white/22 ring-white/10'
            }`}
          />{' '}
          Min~Max 波动烟雾
        </span>
        <span className="inline-flex items-center gap-1">
          <span
            className={`w-3 h-2 rounded-xs inline-block ring-1 ring-inset ${
              light ? 'bg-black/48 ring-black/15' : 'bg-white/42 ring-white/10'
            }`}
          />{' '}
          Mean±σ 核心带
        </span>
        <span className="inline-flex items-center gap-1">
          <span
            className="w-3 h-0.5 inline-block rounded-full"
            style={{ backgroundColor: light ? '#16c60c' : '#26FF00' }}
          />{' '}
          Mean RTT（按丢包变色）
        </span>
      </div>
    )}
    <div className="flex items-center gap-1.5 shrink-0">
      <span className={`${light ? 'text-[var(--hm-text-secondary)]' : 'text-[var(--hm-muted)]'} font-medium`}>
        丢包色阶:
      </span>
      {LOSS_COLOR_STOPS.map((st) => (
        <span
          key={st.label}
          className={`inline-flex items-center gap-1 font-mono text-[var(--hm-text-secondary)] ${
            light ? 'font-medium' : ''
          }`}
        >
          <span
            className={`w-2.5 h-2 rounded-xs inline-block ring-1 ring-inset ${
              light ? 'ring-black/20' : 'ring-white/10'
            }`}
            style={{ backgroundColor: light && st.lightColor ? st.lightColor : st.color }}
          />
          {st.label}
        </span>
      ))}
    </div>
  </div>
);

interface SingleSmokePingProps {
  item: SmokePingLineItem;
  fromMs?: number;
  toMs?: number;
  height?: number;
  compact?: boolean;
  metricStat?: 'p50' | 'p95' | 'max';
  sharedYBounds?: { min: number; max: number } | null;
  peakClip?: number;
  onPeakClipChange?: (next: number) => void;
  sharedClipCapMs?: number | null;
  scatterClipRange?: ScatterClipRange | null;
  onClearScatterClipRange?: () => void;
  displayMode?: SmokePingDisplayMode;
  onDisplayModeChange?: (next: SmokePingDisplayMode) => void;
  onTimeRangeSelect?: (fromMs: number, toMs: number) => void;
  fullscreenOpen?: boolean;
  onFullscreenOpenChange?: (open: boolean) => void;
  fullscreenToolbarExtra?: React.ReactNode;
  loading?: boolean;
  incidents?: ReadonlyArray<ChartIncidentAnnotation>;
  baselineP50Ms?: number;
  baselineMadMs?: number;
  /** 鼠标悬停/离开该图表卡片时回调（用于与左侧 3D 地球路径联动高亮） */
  onHoverLine?: (line: SmokePingLineItem | null) => void;
}

const SingleSmokePingCard: React.FC<SingleSmokePingProps> = React.memo(({
  item,
  fromMs,
  toMs,
  height = 275,
  compact = false,
  sharedYBounds = null,
  peakClip = 0,
  onPeakClipChange,
  sharedClipCapMs = null,
  scatterClipRange = null,
  onClearScatterClipRange,
  displayMode = 'smoke',
  onDisplayModeChange,
  onTimeRangeSelect,
  fullscreenOpen: controlledFullscreenOpen,
  onFullscreenOpenChange,
  fullscreenToolbarExtra,
  loading = false,
  incidents: propIncidents,
  baselineP50Ms: propBaselineP50Ms,
  baselineMadMs: propBaselineMadMs,
  onHoverLine,
}) => {
  const light = useIsLightMode();
  const isMobile = useIsMobile();
  const isShortLandscape = useIsShortLandscape();
  const isCoarse = useCoarsePointer();
  const isCompactFullscreen = isMobile || isShortLandscape;
  const isTouchZoom = isCoarse || isMobile;
  const [internalFullscreenOpen, setInternalFullscreenOpen] = useState(false);
  const [pendingZoomRange, setPendingZoomRange] = useState<{ fromMs: number; toMs: number } | null>(null);
  const fullscreenOpen = controlledFullscreenOpen !== undefined ? controlledFullscreenOpen : internalFullscreenOpen;
  const setFullscreenOpen = (next: boolean) => {
    if (!next) setPendingZoomRange(null);
    if (onFullscreenOpenChange) onFullscreenOpenChange(next);
    else setInternalFullscreenOpen(next);
  };
  const [localDisplayMode, setLocalDisplayMode] = useState<SmokePingDisplayMode>(displayMode);
  const [localPeakClip, setLocalPeakClip] = useState<number>(peakClip);

  // PC 端与移动端全屏统一开放底部时间滑块缩放，传入 onTimeRangeSelect 时联动「应用为时间范围」闭环
  const enableFullscreenZoom = true;

  useEffect(() => {
    setPendingZoomRange(null);
  }, [fromMs, toMs]);

  useEffect(() => {
    setLocalDisplayMode(displayMode);
  }, [displayMode]);

  useEffect(() => {
    setLocalPeakClip(peakClip);
  }, [peakClip]);

  const activeDisplayMode = onDisplayModeChange ? displayMode : localDisplayMode;
  const activePeakClip = onPeakClipChange ? peakClip : localPeakClip;
  const deferredPeakClip = useDeferredValue(activePeakClip);
  const handleDisplayModeChange = (next: SmokePingDisplayMode) => {
    if (onDisplayModeChange) onDisplayModeChange(next);
    else setLocalDisplayMode(next);
  };
  const handlePeakClipChange = (next: number) => {
    if (onPeakClipChange) onPeakClipChange(next);
    else setLocalPeakClip(next);
  };

  const prepared: PreparedSmokePingData = useMemo(() => {
    const sorted = (item.samples || []).slice().sort((a, b) => a.ts_ms - b.ts_ms);
    const diffs: number[] = [];
    for (let i = 1; i < sorted.length; i++) {
      const d = sorted[i].ts_ms - sorted[i - 1].ts_ms;
      if (d > 0) diffs.push(d);
    }
    const stepMs = diffs.length > 0 ? Math.max(5000, medianOf(diffs)) : 20000;
    const maxGapMs = Math.max(stepMs * 4, 150_000);

    let sentSum = 0;
    let okSum = 0;
    let validMeanSum = 0;
    let validRounds = 0;
    let minVal = Infinity;
    let maxVal = 0;
    const allOkRaw: number[] = [];

    const points: ParsedPoint[] = sorted.map((s) => {
      const rawAll = Array.isArray(s.raw_samples_ms) ? s.raw_samples_ms : [];
      const rawOk = rawAll.filter((v) => typeof v === 'number' && Number.isFinite(v) && v >= 0);
      const unavail = s.status_code === 'icmp_unavailable';
      if (!unavail) {
        sentSum += s.sent_count || rawAll.length;
        okSum += s.success_count || rawOk.length;
      }

      const valid = !unavail && (s.success_count > 0 || rawOk.length > 0) && s.loss_pct < 100;
      const minMs = valid
        ? rawOk.length > 0
          ? Math.min(...rawOk)
          : s.min_ms > 0
            ? s.min_ms
            : s.mean_ms
        : null;
      const maxMs = valid
        ? rawOk.length > 0
          ? Math.max(...rawOk)
          : s.max_ms > 0
            ? s.max_ms
            : s.mean_ms
        : null;
      const meanMs = valid
        ? s.mean_ms > 0
          ? s.mean_ms
          : rawOk.length > 0
            ? rawOk.reduce((a, b) => a + b, 0) / rawOk.length
            : null
        : null;
      const medMs = valid
        ? rawOk.length > 0
          ? medianOf(rawOk)
          : s.p50_ms && s.p50_ms > 0
            ? s.p50_ms
            : meanMs
        : null;
      const stdMs = valid ? Math.max(0, s.stddev_ms || 0) : 0;
      const lowBand = valid && meanMs !== null ? Math.max(minMs ?? 0, meanMs - stdMs) : null;
      const highBand = valid && meanMs !== null ? Math.min(maxMs ?? meanMs + stdMs, meanMs + stdMs) : null;

      if (valid && meanMs !== null) {
        validMeanSum += meanMs;
        validRounds++;
        if (minMs !== null && minMs < minVal) minVal = minMs;
        if (maxMs !== null && maxMs > maxVal) maxVal = maxMs;
        if (rawOk.length > 0) {
          for (const v of rawOk) allOkRaw.push(v);
        } else {
          allOkRaw.push(meanMs);
          if (maxMs !== null && maxMs !== meanMs) allOkRaw.push(maxMs);
        }
      }

      return {
        ts: s.ts_ms,
        valid,
        unavail,
        loss: unavail ? -1 : Number((s.loss_pct ?? 0).toFixed(2)),
        minMs,
        maxMs,
        meanMs,
        medMs,
        p95Ms: valid ? (s.p95_ms > 0 ? s.p95_ms : meanMs) : null,
        stdMs,
        lowBand,
        highBand,
        rawAll,
        rawOk,
        sent: s.sent_count,
        ok: s.success_count,
        ip: s.resolved_ip || '',
        status: s.status_code,
        tcpConnectMs: Number.isFinite(Number(s.tcp_connect_ms)) ? Number(s.tcp_connect_ms) : -1,
        tlsHandshakeMs: Number.isFinite(Number(s.tls_handshake_ms)) ? Number(s.tls_handshake_ms) : -1,
        relayQueueMs: Number.isFinite(Number(s.relay_queue_ms)) ? Number(s.relay_queue_ms) : -1,
      };
    });

    // 按断档拆分成连续有效段（整段闭合绘制，杜绝分段接缝白线）
    const validSegments: ParsedPoint[][] = [];
    let curSeg: ParsedPoint[] = [];
    for (const p of points) {
      if (!p.valid || p.meanMs === null || p.minMs === null || p.maxMs === null) {
        if (curSeg.length > 0) {
          validSegments.push(curSeg);
          curSeg = [];
        }
        continue;
      }
      if (curSeg.length > 0 && p.ts - curSeg[curSeg.length - 1].ts > maxGapMs) {
        validSegments.push(curSeg);
        curSeg = [p];
      } else {
        curSeg.push(p);
      }
    }
    if (curSeg.length > 0) validSegments.push(curSeg);

    // 底部丢包状态条：将连续同色区间合并成无缝长条，彻底消除块间白缝
    const failureSpans: Array<{ startTs: number; endTs: number; color: string }> = [];
    for (let i = 0; i < points.length; i++) {
      const p = points[i];
      const next = i + 1 < points.length ? points[i + 1] : null;
      const endTs = next && next.ts - p.ts <= maxGapMs ? next.ts : p.ts + stepMs;
      const col = lossRateColor(p.loss, light);
      const prevSpan = failureSpans[failureSpans.length - 1];
      if (prevSpan && prevSpan.color === col && Math.abs(p.ts - prevSpan.endTs) <= 1000) {
        prevSpan.endTs = endTs;
      } else {
        failureSpans.push({ startTs: p.ts, endTs, color: col });
      }
    }

    const overallLoss = sentSum > 0 ? ((sentSum - okSum) * 100) / sentSum : 0;
    const overallMean = validRounds > 0 ? validMeanSum / validRounds : 0;
    const sortedOk = allOkRaw.slice().sort((a, b) => a - b);
    const overallP50 =
      sortedOk.length > 0
        ? sortedOk[Math.min(sortedOk.length - 1, Math.max(0, Math.ceil(sortedOk.length * 0.5) - 1))]
        : overallMean;
    const overallP95 =
      sortedOk.length > 0
        ? sortedOk[Math.min(sortedOk.length - 1, Math.max(0, Math.ceil(sortedOk.length * 0.95) - 1))]
        : 0;

    return {
      points,
      validSegments,
      failureSpans,
      allOkRaw,
      sortedOk,
      stepMs,
      maxGapMs,
      sentSum,
      okSum,
      overallLoss,
      overallMean,
      overallP50,
      overallP95,
      minVal: minVal === Infinity ? 0 : minVal,
      maxVal,
    };
  }, [item.samples, light]);

  // 单图削峰上限：直接复用已排序的 sortedOk（O(log n)，零重复排序）
  const localClip = useMemo(
    () => computePeakClipCapFromSorted(prepared.sortedOk, deferredPeakClip),
    [prepared.sortedOk, deferredPeakClip]
  );
  const effectiveCapMs = useMemo(() => {
    if (deferredPeakClip <= 0) return null;
    if (sharedYBounds && sharedClipCapMs !== null) return sharedClipCapMs;
    return localClip.capMs;
  }, [deferredPeakClip, sharedYBounds, sharedClipCapMs, localClip.capMs]);

  const fullscreenCapMs = useMemo(
    () => (deferredPeakClip <= 0 ? null : localClip.capMs),
    [deferredPeakClip, localClip.capMs]
  );

  const inlineDensityMode: ScatterDensityMode = compact ? 'compact' : 'normal';

  const normScatterClip = useMemo(
    () => normalizeScatterClipRange(scatterClipRange),
    [scatterClipRange]
  );

  const scatterResult = useMemo(() => {
    if (activeDisplayMode !== 'scatter') return { samples: [] as LatencyScatterSample[], totalRaw: 0 };
    const { minMs, maxMs } = resolveEffectiveScatterBounds(effectiveCapMs, normScatterClip);
    if (item.liveRoundBudget) return sampleLiveLatencyDots(prepared.points, item.liveRoundBudget, compact ? 2200 : 5000, maxMs, minMs);
    return sampleUniformLatencyScatter(prepared.points, prepared.stepMs, inlineDensityMode, maxMs, minMs);
  }, [activeDisplayMode, prepared.points, prepared.stepMs, inlineDensityMode, effectiveCapMs, normScatterClip, item.liveRoundBudget, compact]);

  const fullscreenScatterResult = useMemo(() => {
    if (!fullscreenOpen || activeDisplayMode !== 'scatter') {
      return { samples: [] as LatencyScatterSample[], totalRaw: 0 };
    }
    const { minMs, maxMs } = resolveEffectiveScatterBounds(fullscreenCapMs, normScatterClip);
    if (item.liveRoundBudget) return sampleLiveLatencyDots(prepared.points, item.liveRoundBudget, 24000, maxMs, minMs);
    return sampleUniformLatencyScatter(prepared.points, prepared.stepMs, 'fullscreen', maxMs, minMs);
  }, [fullscreenOpen, activeDisplayMode, prepared.points, prepared.stepMs, fullscreenCapMs, normScatterClip, item.liveRoundBudget]);

  const suppressAlert = Boolean(item.suppressAlertVisual);
  const resolvedIncidents = suppressAlert ? undefined : (item.incidents ?? propIncidents);
  const resolvedBaselineP50Ms = item.baselineP50Ms ?? propBaselineP50Ms;
  const resolvedBaselineMadMs = item.baselineMadMs ?? propBaselineMadMs;

  const option = useMemo(
    () =>
      buildSmokePingOption({
        itemLabel: item.label,
        routeMode: item.routeMode,
        prepared,
        liveRoundBudget: item.liveRoundBudget,
        scatterSamples: scatterResult.samples,
        fromMs,
        toMs,
        light,
        compact,
        fullscreen: false,
        mobile: isMobile,
        touchZoom: isTouchZoom,
        enableFullscreenZoom: false,
        sharedYBounds,
        cap: effectiveCapMs,
        scatterClipRange: normScatterClip,
        displayMode: activeDisplayMode,
        incidents: resolvedIncidents,
        suppressAlertVisual: suppressAlert,
        baselineP50Ms: resolvedBaselineP50Ms,
        baselineMadMs: resolvedBaselineMadMs,
      }),
    [
      prepared,
      item.label,
      item.routeMode,
      item.liveRoundBudget,
      fromMs,
      toMs,
      light,
      compact,
      isMobile,
      isTouchZoom,
      sharedYBounds,
      effectiveCapMs,
      normScatterClip,
      activeDisplayMode,
      scatterResult,
      resolvedIncidents,
      suppressAlert,
      resolvedBaselineP50Ms,
      resolvedBaselineMadMs,
    ]
  );

  const fullscreenOption = useMemo(() => {
    if (!fullscreenOpen) return null;
    return buildSmokePingOption({
      itemLabel: item.label,
      routeMode: item.routeMode,
      prepared,
      liveRoundBudget: item.liveRoundBudget,
      scatterSamples: fullscreenScatterResult.samples,
      fromMs,
      toMs,
      light,
      compact: false,
      fullscreen: true,
      mobile: isMobile,
      touchZoom: isTouchZoom,
      enableFullscreenZoom,
      sharedYBounds: null,
      cap: fullscreenCapMs,
      scatterClipRange: normScatterClip,
      displayMode: activeDisplayMode,
      incidents: resolvedIncidents,
      suppressAlertVisual: suppressAlert,
      baselineP50Ms: resolvedBaselineP50Ms,
      baselineMadMs: resolvedBaselineMadMs,
    });
  }, [
    fullscreenOpen,
    prepared,
    item.label,
    item.routeMode,
    item.liveRoundBudget,
    fromMs,
    toMs,
    light,
    isMobile,
    isTouchZoom,
    enableFullscreenZoom,
    fullscreenCapMs,
    normScatterClip,
    activeDisplayMode,
    fullscreenScatterResult,
    resolvedIncidents,
    suppressAlert,
    resolvedBaselineP50Ms,
    resolvedBaselineMadMs,
  ]);

  const rawLossColor = lossRateColor(prepared.sentSum > 0 ? prepared.overallLoss : -1, light);
  const lossColor =
    suppressAlert && prepared.sentSum > 0 && prepared.overallLoss > 50
      ? light
        ? '#64748b'
        : '#94a3b8'
      : rawLossColor;
  const lossTextCls = lossTextClassName(
    prepared.sentSum > 0 ? prepared.overallLoss : -1,
    suppressAlert
  );
  const protoFamilyLabel = formatProtocolFamilyTag(item.protocol, item.family);
  const fullRouteDisplay = formatFullRoutePath(item.routePath, undefined, item.routeLabel);
  const routeBadgeText = item.routeLabel?.trim() || fullRouteDisplay;
  const routeBadgeCls = routeBadgeClass(routeBadgeText, item.routeTier);
  const routeBadgeNode = routeBadgeText ? (
    item.onOpenRouteTrace ? (
      <button
        type="button"
        onClick={item.onOpenRouteTrace}
        title={`${fullRouteDisplay}${item.routeDetail ? ` · ${item.routeDetail}` : ''}（点击查看逐跳路由）`}
        className={`inline-flex items-center gap-1 h-5 px-2.5 rounded-full text-[10.5px] leading-none tracking-tight font-semibold border whitespace-nowrap max-w-full min-w-0 hover:brightness-110 transition ${routeBadgeCls}`}
      >
        <Route className="w-3 h-3 shrink-0 opacity-80" />
        <span className="truncate">{routeBadgeText}</span>
      </button>
    ) : (
      <span
        title={`${fullRouteDisplay}${item.routeDetail ? ` · ${item.routeDetail}` : ''}`}
        className={`inline-flex items-center gap-1 h-5 px-2.5 rounded-full text-[10.5px] leading-none tracking-tight font-semibold border whitespace-nowrap max-w-full min-w-0 ${routeBadgeCls}`}
      >
        <Route className="w-3 h-3 shrink-0 opacity-80" />
        <span className="truncate">{routeBadgeText}</span>
      </span>
    )
  ) : null;
  const relayBadgeNode =
    item.routeMode === 'relay' ? (
      <StatusPill
        tone="warn"
        title={`经由中继节点 ${item.relayHostName || '中继'} 转发`}
        className="!px-2 !py-0 h-5 !text-[10px]"
      >
        via {item.relayHostName || '中继'}
      </StatusPill>
    ) : null;
  const pinTitle = item.pinned
    ? '已临时固定（切源时保留）· 点击取消固定'
    : '临时固定此图表（切换观测源时保留，支持跨源同屏对比）';
  const pinAriaLabel = item.pinned ? `取消固定 ${item.label}` : `临时固定 ${item.label}`;
  const canOpenFullscreen = prepared.points.length > 0;
  const removeTitle = item.pinned ? '取消固定并关闭该延迟图' : '关闭该延迟图';
  const removeAriaLabel = `关闭 ${item.label} 延迟图`;
  const actionDefs: Array<{
    key: string;
    icon: React.ReactNode;
    onClick: () => void;
    title: string;
    ariaLabel: string;
    ariaPressed?: boolean;
    className?: string;
  }> = [];
  if (item.onTogglePin) {
    actionDefs.push({
      key: 'pin',
      icon: <Pin className={item.pinned ? 'fill-current' : ''} />,
      onClick: item.onTogglePin,
      title: pinTitle,
      ariaLabel: pinAriaLabel,
      ariaPressed: Boolean(item.pinned),
      className: item.pinned ? 'text-hm-accent' : '',
    });
  }
  if (canOpenFullscreen) {
    actionDefs.push({
      key: 'fullscreen',
      icon: <Maximize2 />,
      onClick: () => setFullscreenOpen(true),
      title: '全屏精细查看',
      ariaLabel: `全屏查看 ${item.label}`,
    });
  }
  if (item.onRemove) {
    actionDefs.push({
      key: 'remove',
      icon: <X />,
      onClick: item.onRemove,
      title: removeTitle,
      ariaLabel: removeAriaLabel,
      className: 'hover:text-hm-error',
    });
  }
  const pinButtonNode = item.onTogglePin ? (
    <GlassButton
      size="sm"
      icon={<Pin className={item.pinned ? 'fill-current' : ''} />}
      onClick={item.onTogglePin}
      aria-pressed={Boolean(item.pinned)}
      className={`w-8 !px-0 shrink-0 ${item.pinned ? 'text-hm-accent' : ''}`}
      title={pinTitle}
      aria-label={pinAriaLabel}
    />
  ) : null;
  const cardActionNode =
    actionDefs.length > 0 ? (
      <div
        role="group"
        aria-label={`${item.label} 图表操作`}
        data-export-ignore=""
        className="inline-flex items-center gap-0.5 shrink-0 -mr-1 -mt-0.5"
      >
        {actionDefs.map((act) => (
          <button
            key={act.key}
            type="button"
            onClick={act.onClick}
            aria-pressed={act.ariaPressed}
            title={act.title}
            aria-label={act.ariaLabel}
            className={`size-6.5 rounded-md inline-flex items-center justify-center transition-colors cursor-pointer [&_svg]:size-3.5 ${
              act.ariaPressed
                ? 'bg-hm-accent/10 text-hm-accent hover:bg-hm-accent/16'
                : 'text-[var(--hm-muted)] hover:text-[var(--hm-text)] hover:bg-black/[0.06] dark:hover:bg-white/[0.10]'
            } ${act.className || ''}`}
          >
            {act.icon}
          </button>
        ))}
      </div>
    ) : null;

  const statsSummaryNode = (
    <div
      data-num-anim="metric"
      data-export-summary-row=""
      className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] tabular-nums text-[var(--hm-muted)]"
    >
      <span>
        P50 <b className="text-[var(--hm-text)]">{prepared.overallP50 > 0 ? fmtMs(prepared.overallP50) : '—'}</b>
      </span>
      <span>
        P95 <b className="text-[var(--hm-text)]">{prepared.overallP95 > 0 ? fmtMs(prepared.overallP95) : '—'}</b>
      </span>
      <span>
        范围{' '}
        <b className="text-[var(--hm-text)]">
          {prepared.minVal > 0 ? `${fmtMs(prepared.minVal)}~${fmtMs(prepared.maxVal)}` : '—'}
        </b>
      </span>
      <span>
        PLR <b className={lossTextCls}>{prepared.sentSum > 0 ? formatLossPct(prepared.overallLoss) : '—'}</b>
      </span>
    </div>
  );

  const showCrossSourceInfo = Boolean(item.crossSourceMode && item.sourceHostName);

  return (
    <div
      data-export-chart-card="smokeping"
      data-export-title={item.label}
      data-export-dot={lossColor}
      data-export-accent={showCrossSourceInfo && item.sourceAccentColor ? item.sourceAccentColor : undefined}
      data-export-mode={activeDisplayMode}
      onMouseEnter={onHoverLine ? () => onHoverLine(item) : undefined}
      onMouseLeave={onHoverLine ? () => onHoverLine(null) : undefined}
      className={`hm-chart-card hm-cv-card p-3.5 sm:p-4 space-y-2 transition-colors duration-150 ${
        item.pinned
          ? 'border-hm-accent/45 ring-1 ring-hm-focus/20'
          : onHoverLine
            ? 'hover:border-hm-accent/35'
            : ''
      }`}
      style={
        showCrossSourceInfo && item.sourceAccentColor
          ? { borderLeftWidth: 3, borderLeftColor: item.sourceAccentColor }
          : undefined
      }
    >
      <div className="space-y-1.5 text-xs">
        <div className="flex items-start justify-between gap-2">
          <div data-export-badges-row="" className="flex flex-wrap items-center gap-1.5 min-w-0 flex-1 pt-0.5">
          <span className="w-2 h-2 rounded-full shrink-0" style={{ backgroundColor: lossColor }} />
          {showCrossSourceInfo && item.sourceAccentColor && (
            <span
              className="inline-flex items-center gap-1 h-5 px-2 rounded-full text-[10px] font-semibold leading-none border whitespace-nowrap shrink-0"
              style={{
                borderColor: `${item.sourceAccentColor}55`,
                backgroundColor: `${item.sourceAccentColor}18`,
                color: item.sourceAccentColor,
              }}
              title={`观测源节点：${item.sourceHostName}${item.sourceIATA ? ` (${item.sourceIATA})` : ''}`}
            >
              <span
                className="w-1.5 h-1.5 rounded-full shrink-0"
                style={{ backgroundColor: item.sourceAccentColor }}
              />
              <span>源{item.sourceIATA ? ` · ${item.sourceIATA}` : ''}</span>
            </span>
          )}
          <span className="font-semibold tracking-tight text-[var(--hm-text)] truncate">{item.label}</span>
          {showCrossSourceInfo && item.targetIATA && (
            <StatusPill tone="neutral" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
              {item.targetIATA}
            </StatusPill>
          )}
          <StatusPill tone="neutral" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
            {protoFamilyLabel}
          </StatusPill>
          {relayBadgeNode}
          {routeBadgeNode}
          {activeDisplayMode === 'scatter' && scatterResult.totalRaw > 0 && (
            <StatusPill
              tone="info"
              title="按时间均匀采样展示延迟分布"
              className="!px-2 !py-0 h-5 font-mono !text-[10px]"
            >
              散点 {scatterResult.samples.length.toLocaleString()}/{scatterResult.totalRaw.toLocaleString()}
            </StatusPill>
          )}
          {activeDisplayMode === 'scatter' && normScatterClip && (
            <StatusPill
              tone="warn"
              title="已同步联动下方直方图的区域削峰范围"
              className="!px-2 !py-0 h-5 font-mono !text-[10px] gap-1"
            >
              <span>
                {normScatterClip.minMs.toFixed(normScatterClip.minMs < 20 ? 1 : 0)}~
                {normScatterClip.maxMs.toFixed(normScatterClip.maxMs < 20 ? 1 : 0)}ms
              </span>
              {onClearScatterClipRange && (
                <button
                  type="button"
                  data-export-ignore=""
                  onClick={onClearScatterClipRange}
                  title="清除直方图联动削峰范围"
                  aria-label="清除直方图联动削峰范围"
                  className="inline-flex items-center justify-center opacity-70 hover:opacity-100 cursor-pointer"
                >
                  <X className="size-2.5" />
                </button>
              )}
            </StatusPill>
          )}
          {effectiveCapMs !== null && !sharedYBounds && !(activeDisplayMode === 'scatter' && normScatterClip) && (
            <StatusPill tone="warn" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
              ≤{effectiveCapMs.toFixed(effectiveCapMs < 20 ? 1 : 0)}ms
            </StatusPill>
          )}
          </div>
          {cardActionNode}
        </div>
        {statsSummaryNode}
      </div>

      {prepared.points.length === 0 ? (
        loading ? (
          <ChartLoadingSkeleton
            height={height}
            compact={compact}
            label="正在加载延迟采样..."
          />
        ) : (
          <div className="h-44 flex items-center justify-center text-xs text-[var(--hm-muted)]">
            该时间范围内暂无探测采样
          </div>
        )
      ) : (
        <EChart
          clearOnKey={activeDisplayMode}
          option={option}
          height={height}
          onTimeRangeSelect={onTimeRangeSelect}
        />
      )}

      <ChartFullscreenModal
        open={fullscreenOpen}
        onClose={() => setFullscreenOpen(false)}
        title={
          <>
            <span className="w-2.5 h-2.5 rounded-full shrink-0" style={{ backgroundColor: lossColor }} />
            <span className="truncate">{item.label}</span>
            <StatusPill tone="neutral" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
              {protoFamilyLabel}
            </StatusPill>
            {relayBadgeNode}
            {routeBadgeNode}
            {activeDisplayMode === 'scatter' && fullscreenScatterResult.totalRaw > 0 && (
              <StatusPill
                tone="info"
                title="全屏高密度均匀采样（≤10,000 全量保留，上限 24,000）"
                className="!px-2 !py-0 h-5 font-mono !text-[10px]"
              >
                全屏散点 {fullscreenScatterResult.samples.length.toLocaleString()}/
                {fullscreenScatterResult.totalRaw.toLocaleString()}
              </StatusPill>
            )}
            {loading && (
              <span className="text-[11px] font-normal text-hm-accent whitespace-nowrap">
                加载中...
              </span>
            )}
          </>
        }
        subtitle={statsSummaryNode}
        toolbar={
          <div className="flex flex-nowrap md:flex-wrap items-center gap-2">
            <SegmentedControl
              size="xs"
              value={activeDisplayMode}
              onChange={(v) => handleDisplayModeChange(v as SmokePingDisplayMode)}
              options={[
                { value: 'smoke', label: '烟雾图' },
                { value: 'scatter', label: '散点图' },
              ]}
            />
            <PeakClipSlider
              compact
              value={activePeakClip}
              onChange={handlePeakClipChange}
              capMs={localClip.capMs}
              clippedCount={localClip.clippedCount}
            />
            {pinButtonNode}
            {fullscreenToolbarExtra && (
              <>
                <span className="h-4 w-px bg-[var(--hm-border)] hidden sm:inline-block shrink-0" />
                {fullscreenToolbarExtra}
              </>
            )}
          </div>
        }
        footer={
          <div className="space-y-2">
            {!isCompactFullscreen &&
              onTimeRangeSelect &&
              pendingZoomRange &&
              pendingZoomRange.toMs > pendingZoomRange.fromMs && (
                <div className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2 rounded-[14px] bg-hm-accent/10 border border-hm-accent/25 text-xs">
                  <div className="flex items-center gap-2 min-w-0">
                    <CalendarRange className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                    <span className="text-[var(--hm-muted)] whitespace-nowrap">滑块已缩放区间</span>
                    <span className="font-mono font-semibold text-[var(--hm-text)] tabular-nums truncate">
                      {formatZoomSpanLabel(pendingZoomRange.fromMs, pendingZoomRange.toMs)}
                    </span>
                  </div>
                  <GlassButton
                    size="sm"
                    material="tinted"
                    icon={<CalendarRange />}
                    iconPosition="start"
                    onClick={() => {
                      onTimeRangeSelect(pendingZoomRange.fromMs, pendingZoomRange.toMs);
                      setPendingZoomRange(null);
                    }}
                    className="hm-primary !px-3 text-[11.5px]"
                  >
                    应用为时间范围
                  </GlassButton>
                </div>
              )}
            <SmokePingLegend displayMode={activeDisplayMode} light={light} />
          </div>
        }
        pendingTimeRange={onTimeRangeSelect && enableFullscreenZoom ? pendingZoomRange : null}
        onApplyTimeRange={
          onTimeRangeSelect
            ? (f, t) => {
                onTimeRangeSelect(f, t);
                setPendingZoomRange(null);
              }
            : undefined
        }
      >
        <div className="flex-1 min-h-0 w-full flex flex-col">
          {prepared.points.length === 0 ? (
            loading ? (
              <div className="flex-1 flex flex-col justify-center">
                <ChartLoadingSkeleton height={320} label="正在加载延迟采样..." />
              </div>
            ) : (
              <div className="flex-1 flex items-center justify-center text-xs text-[var(--hm-muted)]">
                该时间范围内暂无探测采样
              </div>
            )
          ) : (
            fullscreenOption && (
              <EChart
                clearOnKey={activeDisplayMode}
                option={fullscreenOption}
                height="100%"
                onTimeRangeSelect={onTimeRangeSelect}
                onDataZoomRange={onTimeRangeSelect && enableFullscreenZoom ? setPendingZoomRange : undefined}
              />
            )
          )}
        </div>
      </ChartFullscreenModal>
    </div>
  );
});
SingleSmokePingCard.displayName = 'SingleSmokePingCard';

export interface SmokePingChartProps {
  lines: SmokePingLineItem[];
  fromMs?: number;
  toMs?: number;
  metricStat?: 'p50' | 'p95' | 'max';
  /** 是否默认开启多图坐标轴对齐 */
  defaultAlignAxes?: boolean;
  /** 外部受控削峰档位（0~100），不传则内部自管理状态 */
  peakClip?: number;
  onPeakClipChange?: (next: number) => void;
  /** 可选：来自关联直方图的手动区域削峰区间（ms），散点模式同步剔除区间外采样点并收紧纵轴 */
  scatterClipRange?: ScatterClipRange | null;
  onClearScatterClipRange?: () => void;
  /** 展示模式（默认烟雾图，可切换动态均匀采样散点图观察延迟分布） */
  displayMode?: SmokePingDisplayMode;
  onDisplayModeChange?: (next: SmokePingDisplayMode) => void;
  /** Grafana 风格在图表绘图区横向拖拽框选时间范围回调 */
  onTimeRangeSelect?: (fromMs: number, toMs: number) => void;
  /** 单图模式受控全屏开关（用于在全屏内切换 IPv4/IPv6 或时间范围时保持弹窗不关闭） */
  fullscreenOpen?: boolean;
  onFullscreenOpenChange?: (open: boolean) => void;
  /** 注入到全屏弹窗顶栏的扩展工具控件（例如全球看板协议栈与时间选择器） */
  fullscreenToolbarExtra?: React.ReactNode;
  /** 数据加载态提示（用于全屏内切换参数时的即时反馈） */
  loading?: boolean;
  /** 可选：后端权威异常区段（也可直接挂在每条 SmokePingLineItem.incidents 上；无异常时零渲染开销） */
  incidents?: ReadonlyArray<ChartIncidentAnnotation>;
  /** 可选：后端 24h 去污染稳健基线 P50（ms，优先使用各 line.baselineP50Ms） */
  baselineP50Ms?: number;
  /** 可选：后端 24h 稳健基线 MAD（ms，优先使用各 line.baselineMadMs） */
  baselineMadMs?: number;
  /** 可选：鼠标悬停/离开任一曲线卡片时触发（用于与地图对应路径联动高亮） */
  onHoverLine?: (line: SmokePingLineItem | null) => void;
}

export const SmokePingChart: React.FC<SmokePingChartProps> = React.memo(({
  lines,
  fromMs,
  toMs,
  metricStat = 'p50',
  defaultAlignAxes = false,
  peakClip: externalPeakClip,
  onPeakClipChange,
  scatterClipRange = null,
  onClearScatterClipRange,
  displayMode: externalDisplayMode,
  onDisplayModeChange,
  onTimeRangeSelect,
  fullscreenOpen: externalFullscreenOpen,
  onFullscreenOpenChange,
  fullscreenToolbarExtra,
  loading = false,
  incidents,
  baselineP50Ms,
  baselineMadMs,
  onHoverLine,
}) => {
  const light = useIsLightMode();
  const isMobile = useIsMobile();
  const [alignAxes, setAlignAxes] = useState(defaultAlignAxes);
  const [internalPeakClip, setInternalPeakClip] = useState(0);
  const [internalDisplayMode, setInternalDisplayMode] = useState<SmokePingDisplayMode>('smoke');
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false);
  const peakClip = externalPeakClip !== undefined ? externalPeakClip : internalPeakClip;
  const setPeakClip = onPeakClipChange ?? setInternalPeakClip;
  const deferredPeakClip = useDeferredValue(peakClip);
  const displayMode = externalDisplayMode ?? internalDisplayMode;
  const setDisplayMode = onDisplayModeChange ?? setInternalDisplayMode;

  const incidentsByLineKey = useMemo(() => {
    if (!incidents || incidents.length === 0 || lines.length <= 1) return null;
    const map = new Map<string, ChartIncidentAnnotation[]>();
    for (const line of lines) {
      map.set(
        line.key,
        incidents.filter((inc) => !inc.lineKey || inc.lineKey === line.key)
      );
    }
    return map;
  }, [incidents, lines]);

  // 收集全部有效样本的基础极值；仅当开启削峰 (deferredPeakClip > 0) 时才汇总全量数组排序
  const baseRangeStats = useMemo(() => {
    const needValues = deferredPeakClip > 0;
    const allVals: number[] | null = needValues ? [] : null;
    let yMin = Infinity;
    let yMax = 0;
    let tMin = Infinity;
    let tMax = 0;
    let naturalMin = Infinity;
    let naturalMax = -Infinity;
    let hasNatural = false;

    for (const line of lines) {
      const reference = line.baselineP50Ms ?? baselineP50Ms;
      if (reference && Number.isFinite(reference) && reference > 0) {
        yMin = Math.min(yMin, reference);
        yMax = Math.max(yMax, reference);
      }
      const samples = line.samples;
      if (!samples) continue;
      for (let i = 0; i < samples.length; i++) {
        const s = samples[i];
        if (s.ts_ms > 0) {
          if (s.ts_ms < tMin) tMin = s.ts_ms;
          if (s.ts_ms > tMax) tMax = s.ts_ms;
        }
        if (s.status_code === 'icmp_unavailable' || s.loss_pct >= 100) continue;
        const raw = s.raw_samples_ms;
        let rawCount = 0;
        let lo = Infinity;
        let hi = -Infinity;
        if (Array.isArray(raw)) {
          for (let j = 0; j < raw.length; j++) {
            const v = raw[j];
            if (typeof v === 'number' && Number.isFinite(v) && v >= 0) {
              rawCount++;
              if (v < lo) lo = v;
              if (v > hi) hi = v;
              if (allVals) allVals.push(v);
            }
          }
        }
        if (rawCount > 0) {
          if (lo < naturalMin) naturalMin = lo;
          if (hi > naturalMax) naturalMax = hi;
          hasNatural = true;
        } else {
          if (s.mean_ms > 0) {
            if (s.mean_ms < naturalMin) naturalMin = s.mean_ms;
            if (s.mean_ms > naturalMax) naturalMax = s.mean_ms;
            hasNatural = true;
            if (allVals) allVals.push(s.mean_ms);
            if (s.max_ms > s.mean_ms) {
              if (s.max_ms > naturalMax) naturalMax = s.max_ms;
              if (allVals) allVals.push(s.max_ms);
            }
          }
          lo = s.min_ms > 0 ? s.min_ms : s.mean_ms;
          hi = s.max_ms > 0 ? s.max_ms : s.mean_ms;
        }
        if (lo > 0 && lo < yMin) yMin = lo;
        if (hi > yMax) yMax = hi;
      }
    }

    const sortedAll = allVals && allVals.length > 0 ? allVals.sort((a, b) => a - b) : null;
    return {
      yMin,
      yMax,
      tMin,
      tMax,
      naturalMin: hasNatural ? naturalMin : 0,
      naturalMax: hasNatural ? naturalMax : 0,
      sortedAll,
    };
  }, [lines, baselineP50Ms, deferredPeakClip > 0]);

  const globalStats = useMemo(() => {
    const clipRes =
      deferredPeakClip > 0 && baseRangeStats.sortedAll
        ? computePeakClipCapFromSorted(baseRangeStats.sortedAll, deferredPeakClip)
        : {
            capMs: null,
            clippedCount: 0,
            naturalMax: baseRangeStats.naturalMax,
            naturalMin: baseRangeStats.naturalMin,
          };

    let y: { min: number; max: number } | null = null;
    if (alignAxes && lines.length >= 2 && baseRangeStats.yMin !== Infinity && baseRangeStats.yMax > 0) {
      const effectiveMax = clipRes.capMs !== null ? Math.min(baseRangeStats.yMax, clipRes.capMs) : baseRangeStats.yMax;
      const pad = Math.max(effectiveMax <= 20 ? 0.5 : 2, (effectiveMax - baseRangeStats.yMin) * 0.1);
      const step = effectiveMax <= 20 ? 1 : 5;
      y = {
        min: Math.max(0, Math.floor((baseRangeStats.yMin - pad) / step) * step),
        max: clipRes.capMs !== null ? clipRes.capMs : Math.ceil((effectiveMax + pad) / step) * step,
      };
    }

    const xMin = fromMs ?? (baseRangeStats.tMin !== Infinity ? baseRangeStats.tMin : undefined);
    const xMax = toMs ?? (baseRangeStats.tMax > 0 ? baseRangeStats.tMax : undefined);
    return { y, xMin, xMax, clipRes };
  }, [alignAxes, lines.length, baseRangeStats, fromMs, toMs, deferredPeakClip]);

  if (lines.length === 0) return null;

  const isMulti = lines.length > 1;
  const inlineHeight = isMulti ? (isMobile ? 200 : 225) : isMobile ? 220 : 285;
  const hasActiveMobileOption = peakClip > 0 || (isMulti && alignAxes);

  return (
    <div className="space-y-3">
      {/* 工具栏：PC 展示完整工具栏；移动端将 PeakClipSlider 与坐标轴对齐收进右上角菜单按钮 */}
      {isMobile ? (
        <div className="flex items-center justify-between gap-2 text-xs">
          <div className="flex items-center gap-2 min-w-0">
            <SegmentedControl
              size="xs"
              value={displayMode}
              onChange={(v) => setDisplayMode(v as SmokePingDisplayMode)}
              options={[
                { value: 'smoke', label: '烟雾图' },
                { value: 'scatter', label: '散点图' },
              ]}
            />
            {isMulti && (
              <span className="text-[11px] text-[var(--hm-muted)] whitespace-nowrap">{lines.length} 线</span>
            )}
          </div>

          <GlassButton
            size="sm"
            onClick={() => setMobileMenuOpen(true)}
            aria-label="图表削峰与显示选项"
            icon={<MoreHorizontal />}
            className={`!px-3 ${hasActiveMobileOption ? 'text-hm-accent' : ''}`}
          >
            {peakClip > 0 && globalStats.clipRes.capMs !== null ? (
              <span className="font-mono text-[11px] tabular-nums">
                ≤{globalStats.clipRes.capMs.toFixed(globalStats.clipRes.capMs < 20 ? 1 : 0)}ms
              </span>
            ) : (
              <SlidersHorizontal />
            )}
          </GlassButton>

          <Sheet
            open={mobileMenuOpen}
            onClose={() => setMobileMenuOpen(false)}
            variant="auto"
            desktop="none"
            title="图表显示选项"
            footer={
              <GlassButton
                size="lg"
                material="tinted"
                onClick={() => setMobileMenuOpen(false)}
                className="w-full hm-primary"
              >
                完成
              </GlassButton>
            }
          >
            <div className="space-y-4 text-xs">
              <div className="hm-card-subtle p-3.5 space-y-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-semibold text-[var(--hm-text)] inline-flex items-center gap-1.5">
                    <SlidersHorizontal className="w-3.5 h-3.5 text-hm-accent" />
                    滑动削峰
                  </span>
                  <span className="font-mono text-[11px] tabular-nums">
                    {peakClip <= 0 ? (
                      <span className="text-[var(--hm-muted)]">原貌</span>
                    ) : globalStats.clipRes.capMs !== null ? (
                      <span className="text-hm-accent font-medium">
                        ≤ {globalStats.clipRes.capMs.toFixed(globalStats.clipRes.capMs < 20 ? 1 : 0)}ms
                        {globalStats.clipRes.clippedCount > 0 ? ` (-${globalStats.clipRes.clippedCount}峰)` : ''}
                      </span>
                    ) : (
                      <span className="text-hm-accent font-medium">{peakClip}%</span>
                    )}
                  </span>
                </div>
                <div className="py-1">
                  <RangeSlider
                    value={peakClip}
                    onChange={setPeakClip}
                    min={0}
                    max={100}
                    step={2}
                    size="sm"
                    label=""
                    aria-label="手动削峰上限"
                    showValue={false}
                    theme={light ? 'light' : 'dark'}
                  />
                </div>
                <div className="flex items-center justify-between gap-2 text-[11px] text-[var(--hm-muted)]">
                  <span>裁剪极端毛刺，Tooltip 仍保留真实原值</span>
                  {peakClip > 0 && (
                    <GlassButton
                      size="sm"
                      icon={<RotateCcw />}
                      iconPosition="start"
                      onClick={() => setPeakClip(0)}
                      className="!px-3 text-[11px]"
                    >
                      重置
                    </GlassButton>
                  )}
                </div>
              </div>

              {isMulti && (
                <div className="hm-card-subtle p-3.5 flex items-center justify-between gap-3 min-h-[52px]">
                  <div className="min-w-0">
                    <div className="font-semibold text-[var(--hm-text)]">多图对齐 Y 轴</div>
                    <div className="text-[11px] text-[var(--hm-muted)] mt-0.5 tabular-nums">
                      {alignAxes && globalStats.y
                        ? `统一纵轴范围 ${globalStats.y.min} ~ ${globalStats.y.max} ms`
                        : '多条线路共享相同纵轴刻度便于横向比较'}
                    </div>
                  </div>
                  <Switch
                    checked={alignAxes}
                    onChange={setAlignAxes}
                    label=""
                    aria-label="多图对齐 Y 轴"
                    size="sm"
                    theme={light ? 'light' : 'dark'}
                  />
                </div>
              )}
            </div>
          </Sheet>
        </div>
      ) : (
        <div className="flex flex-wrap items-center justify-between gap-2.5 text-xs">
          <div className="flex flex-wrap items-center gap-3.5">
            <SegmentedControl
              size="xs"
              value={displayMode}
              onChange={(v) => setDisplayMode(v as SmokePingDisplayMode)}
              options={[
                { value: 'smoke', label: '烟雾图' },
                { value: 'scatter', label: '散点图' },
              ]}
            />
            {isMulti && (
              <div className="inline-flex items-center gap-2 select-none">
                <Checkbox
                  checked={alignAxes}
                  onChange={setAlignAxes}
                  label="对齐坐标轴"
                  size="sm"
                  theme={light ? 'light' : 'dark'}
                />
                {alignAxes && globalStats.y && (
                  <span className="text-[11px] font-mono tabular-nums text-hm-accent whitespace-nowrap">
                    ({globalStats.y.min} ~ {globalStats.y.max} ms)
                  </span>
                )}
              </div>
            )}
            <PeakClipSlider
              value={peakClip}
              onChange={setPeakClip}
              capMs={globalStats.clipRes.capMs}
              clippedCount={globalStats.clipRes.clippedCount}
            />
          </div>
          {isMulti && (
            <div className="text-[11px] text-[var(--hm-muted)] tabular-nums whitespace-nowrap">
              共 {lines.length} 条曲线
            </div>
          )}
        </div>
      )}

      <div className="grid grid-cols-1 gap-3">
        {lines.map((line) => {
          const singleControlled = externalFullscreenOpen !== undefined && lines.length === 1;
          const matchedIncidents =
            line.incidents ??
            (incidents && incidents.length > 0
              ? lines.length === 1
                ? incidents
                : incidentsByLineKey?.get(line.key)
              : undefined);
          return (
            <SingleSmokePingCard
              key={singleControlled ? '__single_controlled__' : line.key}
              item={line}
              fromMs={alignAxes ? globalStats.xMin : fromMs}
              toMs={alignAxes ? globalStats.xMax : toMs}
              height={inlineHeight}
              compact={isMobile}
              metricStat={metricStat}
              sharedYBounds={globalStats.y}
              peakClip={deferredPeakClip}
              onPeakClipChange={setPeakClip}
              sharedClipCapMs={globalStats.clipRes.capMs}
              scatterClipRange={scatterClipRange}
              onClearScatterClipRange={onClearScatterClipRange}
              displayMode={displayMode}
              onDisplayModeChange={setDisplayMode}
              onTimeRangeSelect={onTimeRangeSelect}
              fullscreenOpen={singleControlled ? externalFullscreenOpen : undefined}
              onFullscreenOpenChange={singleControlled ? onFullscreenOpenChange : undefined}
              fullscreenToolbarExtra={fullscreenToolbarExtra}
              loading={loading}
              incidents={matchedIncidents}
              baselineP50Ms={baselineP50Ms}
              baselineMadMs={baselineMadMs}
              onHoverLine={onHoverLine}
            />
          );
        })}
      </div>

      {/* 原面板 10 级丢包色阶图例 + 烟雾/散点说明 */}
      <div className="pt-1">
        <SmokePingLegend displayMode={displayMode} light={light} />
      </div>
    </div>
  );
});
