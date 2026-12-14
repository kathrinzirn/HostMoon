import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Maximize2, Pin, RotateCcw } from 'lucide-react';
import {
  GlassButton,
  GlassButtonGroup,
  GlassButtonGroupItem,
  GlassButtonGroupSeparator,
  useIsDarkTheme,
} from '@/components/ui/GlassPrimitives';
import { StatusPill } from './ui/GlassSurface';
import { EChart } from './EChart';
import { ChartFullscreenModal } from './ChartFullscreenModal';
import { escapeHtml, fmtMs } from '../api';
import { SmokePingLineItem } from './SmokePingChart';
import { SegmentedControl } from './SegmentedControl';
import { CompactChartLegend, type CompactChartLegendEntry } from './network/CompactChartLegend';
import { useIsMobile } from '../hooks/useMediaQuery';
import {
  buildSmartHistogram,
  fmtBucketEdge,
  histQuantile,
  resolveDragClipRange,
  type HistogramBucketMode,
  type HistogramClipRange,
  type HistogramInputSeries,
  type HistogramSlot,
  type SmartHistogramResult,
} from '../utils/latencyHistogram';
import { buildCompactLegendItems, formatProtocolFamilyTag } from '../utils/networkLabels';

// 与后端 pkg/model/network.go 的 HistBoundsMs 保持严格一致，用于无原始采样时的平滑降级回退
const HIST_BOUNDS_MS = [
  0.2, 0.5, 1, 2, 5, 10, 15, 20,
  30, 40, 50, 65, 80, 100, 120, 140,
  160, 180, 200, 230, 260, 300, 350, 400,
  500, 650, 800, 1000, 1500, 2500, 5000, 10000,
];

const intFormatter = new Intl.NumberFormat();

const SERIES_PALETTE = ['#38bdf8', '#f59e0b', '#a855f7', '#10b981', '#fb7185', '#22d3ee', '#eab308', '#f97316', '#60a5fa'];

const BUCKET_MODE_OPTIONS: Array<{ value: HistogramBucketMode; label: string }> = [
  { value: 'auto', label: '自动' },
  { value: '0.5', label: '0.5ms' },
  { value: '1', label: '1ms' },
  { value: '2', label: '2ms' },
  { value: '5', label: '5ms' },
  { value: '10', label: '10ms' },
  { value: '20', label: '20ms' },
];

export type HistogramTailMode = 'raw' | 'compress' | 'clip';

export interface HistogramPinSnapshot {
  bucketMode: HistogramBucketMode;
  tailMode: HistogramTailMode;
  manualClipRange?: HistogramClipRange | null;
}

export interface HistogramCrossSourceBadge {
  id: string;
  name: string;
  iata?: string;
  color: string;
}

const TAIL_MODE_OPTIONS: Array<{ value: HistogramTailMode; label: string; title: string }> = [
  { value: 'raw', label: '原始', title: '按完整横轴展示原始延迟分布（不收缩空轴、不削峰）' },
  { value: 'compress', label: '收缩', title: '自动收缩离群远桶之间的连续空横轴，兼顾主分布分辨力与完整离群观测' },
  {
    value: 'clip',
    label: '削峰',
    title: '自动裁剪 >P99.5 极端毛刺，或直接在直方图画布上横向拖动手动控制削峰范围',
  },
];

export interface LatencyHistogramProps {
  lines: SmokePingLineItem[];
  title?: string;
  /** 嵌入式无外框渲染（用于详情卡片内部视图切换，避免双层卡片套壳） */
  embedded?: boolean;
  /** 整张直方图面板是否已临时固定 */
  pinned?: boolean;
  /** 点击直方图图钉按钮，透传当前桶宽、尾部模式与手动削峰快照 */
  onTogglePin?: (snapshot: HistogramPinSnapshot) => void;
  /** 初始桶宽（用于还原固定直方图的配置） */
  initialBucketMode?: HistogramBucketMode;
  /** 初始尾部模式（用于还原固定直方图的配置） */
  initialTailMode?: HistogramTailMode;
  /** 初始手动削峰范围（用于还原固定直方图的拖拽削峰配置） */
  initialManualClipRange?: HistogramClipRange | null;
  /** 桶宽、尾部模式或手动削峰范围变更回调（用于同步持久化已固定卡片配置） */
  onSettingsChange?: (snapshot: HistogramPinSnapshot) => void;
  /** 跨源固定对比时的左侧专属色条颜色 */
  accentColor?: string;
  /** 跨源对比源节点身份徽标列表 */
  crossSourceBadges?: ReadonlyArray<HistogramCrossSourceBadge>;
  /** 卡片标题旁附加胶囊（如 TCP · IPv4、中继节点标识等） */
  headerBadges?: React.ReactNode;
  /** 卡片表面材质：panel 为一级独立 hm-card；subcard 为统一内嵌图表子卡 hm-chart-card（与烟雾/散点/叠加图完全一致） */
  surface?: 'panel' | 'subcard';
  /** 外部递增以重置手动框选削峰范围（用于从上方散点图同步清除） */
  resetClipNonce?: number;
  /** 鼠标悬停/离开图例、统计表行或单线直方图卡片时回调对应曲线 key */
  onHoverLineKey?: (key: string | null) => void;
}

interface LineDistStats {
  key: string;
  label: string;
  shortLabel: string;
  fullLabel: string;
  seriesName: string;
  tag?: string;
  protoFamilyTag: string;
  pinned?: boolean;
  onTogglePin?: () => void;
  onUnpin?: () => void;
  sourceAccentColor?: string;
  sourceIATA?: string;
  crossSourceMode?: boolean;
  color: string;
  values: number[];
  sentCount: number;
  okCount: number;
  lossPct: number;
  minMs: number;
  p50Ms: number;
  meanMs: number;
  p95Ms: number;
  p99Ms: number;
  maxMs: number;
  stdDevMs: number;
  fromRaw: boolean;
}

function useIsLightMode(): boolean {
  return !useIsDarkTheme();
}

/**
 * 智能 X 轴刻度去重器：
 * - 优先展示段起点（尤其断轴后恢复的真实毫秒起点）与末尾离群刻度，按屏幕槽密度自动稀疏化；
 * - 仅在 `gap` 槽与左右相邻毫秒标签保有足够安全间距时才在底部绘制 `{gap|⋯}`；
 *   当 `gap` 紧邻末端或相邻毫秒标签较密时省略底部 `⋯` 文字（由画布虚线带与 `//` 断轴标示承载），
 *   彻底杜绝 `⋯` 与相邻 `48.5ms` 等末端刻度轻触重叠。
 */
function computeVisibleTicks(slots: ReadonlyArray<HistogramSlot>, fullscreen: boolean, mobile = false): string[] {
  const n = slots.length;
  const out = new Array<string>(n).fill('');
  if (n === 0) return out;

  const maxBinLabels = fullscreen ? (mobile ? 10 : 18) : mobile ? 6 : 10;
  const minStep = Math.max(1, Math.ceil(n / maxBinLabels));
  const leftGapGuard = n > 40 ? 3 : n > 18 ? 2 : 1;

  const isGap = new Array<boolean>(n).fill(false);
  const gapIndices: number[] = [];
  for (let i = 0; i < n; i++) {
    if (slots[i].kind === 'gap') {
      isGap[i] = true;
      gapIndices.push(i);
    }
  }

  let lastBinLabelIdx = -Infinity;
  const canPlace = (idx: number, minDist: number): boolean => {
    if (isGap[idx]) return false;
    if (idx - lastBinLabelIdx < minDist) return false;
    for (let d = 1; d <= leftGapGuard; d++) {
      if (idx + d < n && isGap[idx + d]) return false;
    }
    return true;
  };

  let segStart = 0;
  while (segStart < n) {
    if (isGap[segStart]) {
      segStart++;
      continue;
    }
    let segEnd = segStart;
    while (segEnd + 1 < n && !isGap[segEnd + 1]) segEnd++;

    const segLen = segEnd - segStart + 1;
    const isTailSoloAfterGap = segStart === n - 1 && segStart > 0 && isGap[segStart - 1];
    const startMinDist =
      segStart === 0
        ? 0
        : isTailSoloAfterGap
          ? Math.max(2, leftGapGuard)
          : Math.max(2, Math.ceil(minStep * 0.6));
    if (segStart - lastBinLabelIdx >= startMinDist) {
      const s = slots[segStart];
      if (s.kind === 'bin') {
        out[segStart] = `${s.axisTick}ms`;
        lastBinLabelIdx = segStart;
      }
    }

    if (segLen > 1) {
      for (let idx = segStart + minStep; idx <= segEnd; idx += minStep) {
        if (canPlace(idx, minStep)) {
          const s = slots[idx];
          if (s.kind === 'bin') {
            out[idx] = `${s.axisTick}ms`;
            lastBinLabelIdx = idx;
          }
        }
      }
      if (segEnd === n - 1 && segEnd - lastBinLabelIdx >= Math.max(2, Math.ceil(minStep * 0.7))) {
        const s = slots[segEnd];
        if (s.kind === 'bin') {
          out[segEnd] = `${s.axisTick}ms`;
          lastBinLabelIdx = segEnd;
        }
      }
    }

    segStart = segEnd + 1;
  }

  // 仅在 gap 与左右任意已展示毫秒标签距离足够安全、且不紧贴最末端孤立槽时展示底部 `{gap|⋯}`，杜绝轻触
  const gapTouchDist = n > 42 ? 2 : n > 14 ? 1 : 0;
  for (const g of gapIndices) {
    if (g >= n - 2) continue;
    let nearest = Infinity;
    for (let i = 0; i < n; i++) {
      if (out[i]) {
        const d = Math.abs(i - g);
        if (d < nearest) nearest = d;
      }
    }
    if (nearest > gapTouchDist) {
      out[g] = '{gap|⋯}';
    }
  }

  return out;
}

function formatClipRangeLabel(range: HistogramClipRange): string {
  return range.minMs <= 0
    ? `≤ ${fmtBucketEdge(range.maxMs)}ms`
    : `${fmtBucketEdge(range.minMs)}~${fmtBucketEdge(range.maxMs)}ms`;
}

function formatHistogramMeta(hist: SmartHistogramResult, tailMode: HistogramTailMode): string {
  const parts: string[] = [
    `${hist.autoSelected ? '自动' : '桶宽'} ${fmtBucketEdge(hist.bucketSize)}ms`,
  ];
  if (hist.appliedClipRange) {
    parts.push(`手动削峰 ${formatClipRangeLabel(hist.appliedClipRange)}`);
  }
  if (hist.compressedGapCount > 0) {
    parts.push(`收缩 ${hist.compressedGapCount} 段空轴（省略 ${intFormatter.format(hist.totalOmittedBins)} 桶）`);
  }
  if (hist.clippedCount > 0) {
    parts.push(
      tailMode === 'clip'
        ? `已削峰 ${intFormatter.format(hist.clippedCount)} 个点`
        : `已折叠 ${intFormatter.format(hist.clippedCount)} 个尾部离群点`
    );
  }
  return parts.join(' · ');
}

interface BuildHistogramOptionParams {
  hist: SmartHistogramResult;
  lineStats: ReadonlyArray<LineDistStats>;
  hiddenKeys: ReadonlySet<string>;
  light: boolean;
  fullscreen: boolean;
  mobile: boolean;
}

function buildHistogramChartOption({
  hist,
  lineStats,
  hiddenKeys,
  light,
  fullscreen,
  mobile,
}: BuildHistogramOptionParams) {
  const isSingle = lineStats.length === 1;
  const slots = hist.slots;
  const visibleTicks = computeVisibleTicks(slots, fullscreen, mobile);
  const gapIndices: number[] = [];
  for (let i = 0; i < slots.length; i++) {
    if (slots[i].kind === 'gap') gapIndices.push(i);
  }

  const tooltipBg = light ? 'rgba(255, 255, 255, 0.72)' : 'rgba(15, 20, 32, 0.72)';
  const tooltipBorder = light ? 'rgba(15, 23, 42, 0.11)' : 'rgba(255, 255, 255, 0.14)';
  const tooltipText = light ? '#0f172a' : '#f8fafc';
  const tooltipMuted = light ? '#475569' : '#94a3b8';
  const tooltipAccent = light ? '#b45309' : '#fbbf24';

  const gapBandFill = light ? 'rgba(148, 163, 184, 0.14)' : 'rgba(148, 163, 184, 0.08)';
  const gapBandBorder = light ? 'rgba(100, 116, 139, 0.24)' : 'rgba(148, 163, 184, 0.20)';
  const gapSlashBottom = light ? 'rgba(71, 85, 105, 0.85)' : 'rgba(148, 163, 184, 0.85)';
  const gapSlashMid = light ? 'rgba(100, 116, 139, 0.48)' : 'rgba(148, 163, 184, 0.48)';
  const surfaceBg = light ? '#ffffff' : '#0e1422';

  const barSeries: any[] = hist.seriesData.map((sd, sIdx) => {
    const stat = lineStats[sIdx];
    const isFirst = sIdx === 0;
    return {
      id: `hist_bar_${sIdx}`,
      name: stat?.seriesName ?? sd.key,
      type: 'bar',
      barMaxWidth: isSingle ? (fullscreen ? 32 : 26) : fullscreen ? 20 : 16,
      barGap: '10%',
      itemStyle: {
        color: stat?.color ?? SERIES_PALETTE[sIdx % SERIES_PALETTE.length],
        opacity: isSingle ? 0.84 : 0.74,
        borderRadius: [3, 3, 0, 0],
      },
      data: sd.pcts,
      ...(isFirst && gapIndices.length > 0
        ? {
            markArea: {
              silent: true,
              z: 1,
              itemStyle: {
                color: gapBandFill,
                borderColor: gapBandBorder,
                borderWidth: 1,
                borderType: 'dashed',
              },
              data: gapIndices.map((idx) => [{ xAxis: idx }, { xAxis: idx }]),
            },
          }
        : {}),
    };
  });

  // 叠加匿名 custom 系列在每个 gap 槽的中间与底部轴线处绘制精致双斜杠断轴标识（//），不参与图例
  const gapCustomSeries: any[] =
    gapIndices.length > 0
      ? [
          {
            type: 'custom',
            silent: true,
            legendHoverLink: false,
            clip: false,
            z: 6,
            tooltip: { show: false },
            data: gapIndices.map((idx) => [idx, 0]),
            renderItem: (params: any, api: any) => {
              const slotIdx = api.value(0);
              const coordSys = params.coordSys;
              if (!coordSys || typeof slotIdx !== 'number') return null;

              const cx = api.coord([slotIdx, 0])[0];
              const slotW = Math.max(6, coordSys.width / Math.max(1, slots.length));
              const bottomY = coordSys.y + coordSys.height;
              const midY = coordSys.y + coordSys.height * 0.52;

              const halfGap = Math.min(2.6, Math.max(1.5, slotW * 0.16));
              const slantX = Math.min(2.6, Math.max(1.6, slotW * 0.17));
              const halfHBottom = fullscreen ? 5.2 : 4.5;
              const halfHMid = fullscreen ? 6.2 : 5.2;

              const children: any[] = [
                {
                  type: 'rect',
                  shape: {
                    x: cx - halfGap - slantX - 1,
                    y: bottomY - 2,
                    width: (halfGap + slantX + 1) * 2,
                    height: 4,
                  },
                  style: { fill: surfaceBg },
                },
                {
                  type: 'line',
                  shape: {
                    x1: cx - halfGap - slantX,
                    y1: bottomY + halfHBottom,
                    x2: cx - halfGap + slantX,
                    y2: bottomY - halfHBottom,
                  },
                  style: { stroke: gapSlashBottom, lineWidth: 1.4, lineCap: 'round' },
                },
                {
                  type: 'line',
                  shape: {
                    x1: cx + halfGap - slantX,
                    y1: bottomY + halfHBottom,
                    x2: cx + halfGap + slantX,
                    y2: bottomY - halfHBottom,
                  },
                  style: { stroke: gapSlashBottom, lineWidth: 1.4, lineCap: 'round' },
                },
                {
                  type: 'line',
                  shape: {
                    x1: cx - halfGap - slantX,
                    y1: midY + halfHMid,
                    x2: cx - halfGap + slantX,
                    y2: midY - halfHMid,
                  },
                  style: { stroke: gapSlashMid, lineWidth: 1.4, lineCap: 'round' },
                },
                {
                  type: 'line',
                  shape: {
                    x1: cx + halfGap - slantX,
                    y1: midY + halfHMid,
                    x2: cx + halfGap + slantX,
                    y2: midY - halfHMid,
                  },
                  style: { stroke: gapSlashMid, lineWidth: 1.4, lineCap: 'round' },
                },
              ];
              return { type: 'group', children };
            },
          },
        ]
      : [];

  return {
    backgroundColor: 'transparent',
    animation: false,
    tooltip: {
      trigger: 'axis',
      axisPointer: {
        type: 'shadow',
        shadowStyle: {
          color: light ? 'rgba(15,23,42,0.045)' : 'rgba(148,163,184,0.07)',
        },
      },
      backgroundColor: tooltipBg,
      borderColor: tooltipBorder,
      borderWidth: 1,
      padding: [6, 9],
      textStyle: { color: tooltipText, fontSize: 10.5 },
      formatter: (params: any) => {
        const arr = Array.isArray(params) ? params : [params];
        if (arr.length === 0) return '';
        const slotIdx = arr[0]?.dataIndex;
        if (typeof slotIdx !== 'number' || slotIdx < 0 || slotIdx >= slots.length) return '';
        const slot = slots[slotIdx];
        if (!slot) return '';

        if (slot.kind === 'gap') {
          return [
            `<div style="font-weight:600;margin-bottom:3px;color:${tooltipAccent}">已收缩空区间：${escapeHtml(fmtBucketEdge(slot.gapStartMs))} ~ ${escapeHtml(fmtBucketEdge(slot.gapEndMs))} ms</div>`,
            `<div style="color:${tooltipMuted};font-size:11px;font-variant-numeric:tabular-nums">省略 ${intFormatter.format(slot.omittedBins)} 个空桶（0 次采样）</div>`,
          ].join('');
        }

        const rows = arr
          .filter((p: any) => typeof p?.seriesIndex === 'number' && p.seriesIndex < lineStats.length)
          .map((p: any) => {
            const sIdx = p.seriesIndex as number;
            const stat = lineStats[sIdx];
            if (!stat) return '';
            const cnt = slot.counts[sIdx] ?? 0;
            const pct = slot.pcts[sIdx] ?? 0;
            return `<div style="display:flex;align-items:center;justify-content:space-between;gap:14px">
              <span style="display:inline-flex;align-items:center;gap:6px;color:${tooltipText}"><span style="width:8px;height:8px;border-radius:2px;background:${stat.color};flex-shrink:0"></span>${escapeHtml(stat.fullLabel)}</span>
              <span style="font-weight:600;font-variant-numeric:tabular-nums;color:${tooltipText}">${intFormatter.format(cnt)} 次 <span style="color:${tooltipMuted};font-weight:500">(${pct.toFixed(1)}%)</span></span>
            </div>`;
          })
          .filter(Boolean)
          .join('');

        return `<div style="font-weight:600;margin-bottom:4px;color:${tooltipText}">延迟区间: ${escapeHtml(slot.label)} ms</div>${rows}`;
      },
    },
    // 图例已提升至图表正上方自适应 DOM 胶囊栏（彻底杜绝遮挡与 1/3 翻页折叠），此处仅用 selected 驱动系列显隐
    legend: {
      show: false,
      selected: Object.fromEntries(lineStats.map((st) => [st.seriesName, !hiddenKeys.has(st.key)])),
    },
    grid: fullscreen
      ? { left: mobile ? 42 : 56, right: mobile ? 14 : 28, top: 18, bottom: 38 }
      : { left: mobile ? 38 : 50, right: mobile ? 12 : 24, top: 14, bottom: 32 },
    xAxis: {
      type: 'category',
      data: slots.map((s, idx) => (s.kind === 'gap' ? `gap:${idx}` : s.label)),
      axisTick: { show: false, interval: 0 },
      axisLabel: {
        color: light ? '#475569' : '#64748b',
        fontSize: fullscreen ? 11 : 10,
        interval: 0,
        hideOverlap: true,
        margin: 9,
        formatter: (_v: string, idx: number) => visibleTicks[idx] ?? '',
        rich: {
          gap: {
            color: light ? '#b45309' : '#fbbf24',
            fontWeight: 700,
            fontSize: fullscreen ? 13 : 12,
            padding: [0, 1, 0, 1],
          },
        },
      },
      axisLine: { lineStyle: { color: light ? 'rgba(15,23,42,0.16)' : 'rgba(148,163,184,0.16)' } },
    },
    yAxis: {
      type: 'value',
      ...(fullscreen
        ? {
            splitNumber: 8,
            minorTick: { show: true, splitNumber: 2, length: 3 },
            minorSplitLine: {
              show: true,
              lineStyle: { color: light ? 'rgba(15,23,42,0.032)' : 'rgba(148,163,184,0.035)' },
            },
          }
        : {}),
      axisLabel: {
        color: light ? '#475569' : '#64748b',
        fontSize: fullscreen ? 11 : 10,
        formatter: '{value}%',
      },
      splitLine: { lineStyle: { color: light ? 'rgba(15,23,42,0.065)' : 'rgba(148,163,184,0.085)' } },
    },
    series: [...barSeries, ...gapCustomSeries],
  };
}

const LatencyHistogramInner: React.FC<LatencyHistogramProps> = ({
  lines,
  title = '延迟分布直方图',
  embedded = false,
  pinned = false,
  onTogglePin,
  initialBucketMode = 'auto',
  initialTailMode = 'compress',
  initialManualClipRange = null,
  onSettingsChange,
  accentColor,
  crossSourceBadges,
  headerBadges,
  surface = 'panel',
  resetClipNonce = 0,
  onHoverLineKey,
}) => {
  const light = useIsLightMode();
  const isMobile = useIsMobile();
  const [bucketMode, setBucketMode] = useState<HistogramBucketMode>(initialBucketMode);
  const [tailMode, setTailMode] = useState<HistogramTailMode>(initialTailMode);
  const [manualClipRange, setManualClipRange] = useState<HistogramClipRange | null>(initialManualClipRange);
  const [fullscreenOpen, setFullscreenOpen] = useState(false);
  const [hiddenKeys, setHiddenKeys] = useState<Set<string>>(() => new Set());

  const handleBucketChange = (next: HistogramBucketMode) => {
    setBucketMode(next);
    onSettingsChange?.({ bucketMode: next, tailMode, manualClipRange });
  };

  const handleTailChange = (next: HistogramTailMode) => {
    const nextClip = next === 'clip' ? manualClipRange : null;
    setTailMode(next);
    if (next !== 'clip') setManualClipRange(null);
    onSettingsChange?.({ bucketMode, tailMode: next, manualClipRange: nextClip });
  };

  const handleResetManualClip = () => {
    setManualClipRange(null);
    setTailMode('compress');
    onSettingsChange?.({ bucketMode, tailMode: 'compress', manualClipRange: null });
  };

  const prevResetClipNonceRef = useRef(resetClipNonce);
  useEffect(() => {
    if (resetClipNonce === prevResetClipNonceRef.current) return;
    prevResetClipNonceRef.current = resetClipNonce;
    setManualClipRange(null);
    setTailMode((prev) => (prev === 'clip' ? 'compress' : prev));
  }, [resetClipNonce]);

  const compressGaps = tailMode === 'compress';
  const clipOutliers = tailMode === 'clip';

  useEffect(() => {
    const valid = new Set(lines.map((l) => l.key));
    setHiddenKeys((prev) => {
      let changed = false;
      const next = new Set<string>();
      for (const k of prev) {
        if (valid.has(k)) next.add(k);
        else changed = true;
      }
      return changed ? next : prev;
    });
  }, [lines]);

  const toggleLegendKey = (key: string) => {
    setHiddenKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const compactLegendMeta = useMemo(
    () =>
      buildCompactLegendItems(
        lines.map((l) => ({
          key: l.key,
          label: l.label,
          sourceHostId: l.sourceHostId,
          sourceHostName: l.sourceHostName,
          targetName: l.targetName,
          protocol: l.protocol,
          family: l.family,
          routeMode: l.routeMode,
          relayHostName: l.relayHostName,
          pinned: l.pinned,
        }))
      ),
    [lines]
  );

  const lineStats: LineDistStats[] = useMemo(() => {
    return lines.map((line, idx) => {
      const meta = compactLegendMeta[idx];
      const rawVals: number[] = [];
      let sentCount = 0;
      let okCount = 0;

      let hasMissingRaw = false;
      for (const s of line.samples || []) {
        if (s.status_code === 'icmp_unavailable') continue;
        sentCount += s.sent_count || 0;
        okCount += s.success_count || 0;
        if (Array.isArray(s.raw_samples_ms) && s.raw_samples_ms.length > 0) {
          for (const v of s.raw_samples_ms) {
            if (typeof v === 'number' && Number.isFinite(v) && v > 0) {
              rawVals.push(v);
            }
          }
        } else if ((s.success_count || 0) > 0) {
          hasMissingRaw = true;
        }
      }

      const fromRaw = rawVals.length > 0 && !hasMissingRaw;
      const values = fromRaw ? rawVals : [];

      if (!fromRaw) {
        const mergedHist = new Array<number>(HIST_BOUNDS_MS.length).fill(0);
        let histSum = 0;
        for (const s of line.samples || []) {
          if (s.status_code === 'icmp_unavailable') continue;
          if (Array.isArray(s.hist_buckets) && s.hist_buckets.length > 0) {
            for (let i = 0; i < Math.min(s.hist_buckets.length, mergedHist.length); i++) {
              const c = s.hist_buckets[i] || 0;
              mergedHist[i] += c;
              histSum += c;
            }
          } else if (Array.isArray(s.raw_samples_ms) && s.raw_samples_ms.length > 0) {
            for (const v of s.raw_samples_ms) {
              if (typeof v === 'number' && Number.isFinite(v) && v > 0) {
                let bi = HIST_BOUNDS_MS.length - 1;
                for (let k = 0; k < HIST_BOUNDS_MS.length; k++) {
                  if (v <= HIST_BOUNDS_MS[k]) {
                    bi = k;
                    break;
                  }
                }
                mergedHist[bi]++;
                histSum++;
              }
            }
          }
        }
        if (histSum > 0) {
          for (let i = 0; i < mergedHist.length; i++) {
            const cnt = mergedHist[i];
            if (cnt <= 0) continue;
            const lo = i === 0 ? 0 : HIST_BOUNDS_MS[i - 1];
            const hi = HIST_BOUNDS_MS[i];
            const mid = (lo + Math.min(hi, lo + 500)) / 2;
            const capped = Math.min(cnt, 2000);
            for (let k = 0; k < capped; k++) values.push(mid);
          }
        } else {
          for (const s of line.samples || []) {
            if (s.success_count > 0 && s.mean_ms > 0) values.push(s.mean_ms);
          }
        }
      }

      const sorted = values.slice().sort((a, b) => a - b);
      const n = sorted.length;
      const meanMs = n > 0 ? sorted.reduce((a, b) => a + b, 0) / n : 0;
      let variance = 0;
      if (n > 0) {
        for (const v of sorted) {
          const d = v - meanMs;
          variance += d * d;
        }
        variance /= n;
      }

      return {
        key: line.key,
        label: line.label,
        shortLabel: meta?.shortLabel || line.label,
        fullLabel: meta?.fullLabel || line.label,
        seriesName: meta?.seriesName || line.label,
        tag: meta?.tag,
        protoFamilyTag: formatProtocolFamilyTag(line.protocol, line.family),
        pinned: Boolean(line.pinned),
        onTogglePin: line.onTogglePin,
        onUnpin: line.pinned && line.onTogglePin ? line.onTogglePin : undefined,
        sourceAccentColor: line.sourceAccentColor,
        sourceIATA: line.sourceIATA,
        crossSourceMode: line.crossSourceMode,
        color: SERIES_PALETTE[idx % SERIES_PALETTE.length],
        values: sorted,
        sentCount,
        okCount,
        lossPct: sentCount > 0 ? ((sentCount - okCount) * 100) / sentCount : 0,
        minMs: n > 0 ? sorted[0] : 0,
        p50Ms: histQuantile(sorted, 0.5),
        meanMs,
        p95Ms: histQuantile(sorted, 0.95),
        p99Ms: histQuantile(sorted, 0.99),
        maxMs: n > 0 ? sorted[n - 1] : 0,
        stdDevMs: Math.sqrt(variance),
        fromRaw,
      };
    });
  }, [lines, compactLegendMeta]);

  const inputSeries: HistogramInputSeries[] = useMemo(
    () =>
      lineStats.map((ls) => ({
        key: ls.key,
        values: ls.values,
        fromRaw: ls.fromRaw,
      })),
    [lineStats]
  );

  // 当切换线路/源导致原手动削峰范围与新样本完全无交集时，自动释放手动范围避免误空图
  useEffect(() => {
    if (!manualClipRange) return;
    let totalSamples = 0;
    let hasHit = false;
    for (const ls of lineStats) {
      totalSamples += ls.values.length;
      if (!hasHit && ls.values.some((v) => v >= manualClipRange.minMs && v <= manualClipRange.maxMs)) {
        hasHit = true;
      }
    }
    if (totalSamples > 0 && !hasHit) {
      setManualClipRange(null);
      onSettingsChange?.({ bucketMode, tailMode, manualClipRange: null });
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [lineStats, manualClipRange]);

  const histogramData = useMemo(
    () =>
      buildSmartHistogram(inputSeries, {
        bucketMode,
        clipOutliers,
        compressGaps,
        fullscreen: false,
        manualClipRange: clipOutliers ? manualClipRange : null,
      }),
    [inputSeries, bucketMode, clipOutliers, compressGaps, manualClipRange]
  );

  const fullscreenHistogramData = useMemo(() => {
    if (!fullscreenOpen) return null;
    return buildSmartHistogram(inputSeries, {
      bucketMode,
      clipOutliers,
      compressGaps,
      fullscreen: true,
      manualClipRange: clipOutliers ? manualClipRange : null,
    });
  }, [fullscreenOpen, inputSeries, bucketMode, clipOutliers, compressGaps, manualClipRange]);

  const handleDragClipSelect = (slots: ReadonlyArray<HistogramSlot>, startIdx: number, endIdx: number) => {
    const range = resolveDragClipRange(slots, startIdx, endIdx);
    if (!range) return;
    // 防呆：仅当框选范围内至少包含 1 个有效采样点时生效
    const hasSampleInRange = lineStats.some((ls) =>
      ls.values.some((v) => v >= range.minMs && v <= range.maxMs)
    );
    if (!hasSampleInRange) return;
    setManualClipRange(range);
    setTailMode('clip');
    onSettingsChange?.({ bucketMode, tailMode: 'clip', manualClipRange: range });
  };

  const formatDragClipLabel = (slots: ReadonlyArray<HistogramSlot>, startIdx: number, endIdx: number): string => {
    const range = resolveDragClipRange(slots, startIdx, endIdx);
    if (!range) return '';
    return `削峰保留 ${formatClipRangeLabel(range)}`;
  };

  const chartOpt = useMemo(
    () =>
      buildHistogramChartOption({
        hist: histogramData,
        lineStats,
        hiddenKeys,
        light,
        fullscreen: false,
        mobile: isMobile,
      }),
    [histogramData, lineStats, hiddenKeys, light, isMobile]
  );

  const fullscreenChartOpt = useMemo(() => {
    if (!fullscreenOpen || !fullscreenHistogramData || fullscreenHistogramData.slots.length === 0) return null;
    return buildHistogramChartOption({
      hist: fullscreenHistogramData,
      lineStats,
      hiddenKeys,
      light,
      fullscreen: true,
      mobile: isMobile,
    });
  }, [fullscreenOpen, fullscreenHistogramData, lineStats, hiddenKeys, light, isMobile]);

  const legendEntries: CompactChartLegendEntry[] = useMemo(
    () =>
      lineStats.map((st) => ({
        key: st.key,
        shortLabel: st.shortLabel,
        fullLabel: st.fullLabel,
        color: st.color,
        tag: st.tag,
        pinned: st.pinned,
        hidden: hiddenKeys.has(st.key),
        onUnpin: st.onUnpin,
      })),
    [lineStats, hiddenKeys]
  );

  if (lines.length === 0) return null;

  const hasData = histogramData.slots.length > 0;
  const inlineMetaText = hasData ? formatHistogramMeta(histogramData, tailMode) : '';
  const fullscreenMetaText =
    fullscreenHistogramData && fullscreenHistogramData.slots.length > 0
      ? formatHistogramMeta(fullscreenHistogramData, tailMode)
      : '';

  const pinTitle = pinned
    ? '已临时固定此直方图（切源后保留独立对比）· 点击取消固定'
    : '临时固定此直方图（保留当前线路与桶宽设置，切源后可同屏对比）';
  const pinAriaLabel = pinned ? `取消固定 ${title}` : `固定 ${title}`;

  const renderToolbar = (showFullscreenBtn: boolean) => {
    const canFs = showFullscreenBtn && hasData;
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs max-w-full min-w-0">
        <SegmentedControl
          size="xs"
          mono
          scrollable={isMobile}
          value={bucketMode}
          onChange={handleBucketChange}
          options={BUCKET_MODE_OPTIONS}
        />

        <SegmentedControl
          size="xs"
          value={tailMode}
          onChange={handleTailChange}
          options={TAIL_MODE_OPTIONS}
        />

        {tailMode === 'clip' && manualClipRange && (
          <GlassButton
            size="sm"
            icon={<RotateCcw />}
            iconPosition="start"
            onClick={handleResetManualClip}
            className="!px-3 text-[11.5px] text-hm-warn"
            title="清除手动拖拽削峰范围并恢复完整分布（也可双击图内快速重置）"
            aria-label="重置手动削峰"
          >
            <span className="hidden sm:inline">重置</span>
          </GlassButton>
        )}

        {onTogglePin && canFs ? (
          <GlassButtonGroup size="sm" material="clear" aria-label="直方图操作">
            <GlassButtonGroupItem
              onClick={() => onTogglePin({ bucketMode, tailMode, manualClipRange })}
              aria-pressed={pinned}
              title={pinTitle}
              aria-label={pinAriaLabel}
              className={`!px-2.5 text-[11.5px] ${pinned ? 'text-hm-accent' : ''}`}
            >
              <Pin className={pinned ? 'fill-current' : ''} />
              <span className="hidden sm:inline">{pinned ? '已固定' : '固定'}</span>
            </GlassButtonGroupItem>
            <GlassButtonGroupSeparator />
            <GlassButtonGroupItem
              onClick={() => setFullscreenOpen(true)}
              title="全屏精细查看"
              aria-label={`全屏查看${title}`}
              className="!px-0 w-7"
            >
              <Maximize2 />
            </GlassButtonGroupItem>
          </GlassButtonGroup>
        ) : (
          <>
            {onTogglePin && (
              <GlassButton
                size="sm"
                icon={<Pin className={pinned ? 'fill-current' : ''} />}
                iconPosition="start"
                onClick={() => onTogglePin({ bucketMode, tailMode, manualClipRange })}
                aria-pressed={pinned}
                className={`!px-3 text-[11.5px] ${pinned ? 'text-hm-accent' : ''}`}
                title={pinTitle}
                aria-label={pinAriaLabel}
              >
                <span className="hidden sm:inline">{pinned ? '已固定' : '固定'}</span>
              </GlassButton>
            )}
            {canFs && (
              <GlassButton
                size="sm"
                icon={<Maximize2 />}
                onClick={() => setFullscreenOpen(true)}
                className="w-8 !px-0"
                title="全屏精细查看"
                aria-label={`全屏查看${title}`}
              />
            )}
          </>
        )}
      </div>
    );
  };

  // 移动端统计卡片（消除 10 列宽表横滚，零截断）
  const renderMobileStatsCards = (compact = false) => (
    <div
      className={`md:hidden space-y-2 tabular-nums ${
        compact ? 'max-h-36 overflow-y-auto' : 'pt-2 border-t border-[var(--hm-border)]'
      }`}
    >
      {lineStats.map((st) => (
        <div key={st.key} className="hm-card-subtle p-2.5 space-y-2 text-xs">
          <div className="flex items-start justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0 flex-1 flex-wrap">
              <span className="w-2.5 h-2.5 rounded-xs shrink-0" style={{ backgroundColor: st.color }} />
              {st.crossSourceMode && st.sourceAccentColor && st.sourceIATA && (
                <span
                  className="px-1 py-0.5 rounded font-mono text-[9.5px] font-semibold border whitespace-nowrap shrink-0"
                  style={{
                    borderColor: `${st.sourceAccentColor}55`,
                    backgroundColor: `${st.sourceAccentColor}18`,
                    color: st.sourceAccentColor,
                  }}
                >
                  源 · {st.sourceIATA}
                </span>
              )}
              <span className="font-medium text-[var(--hm-text)] break-words leading-snug">{st.label}</span>
              <StatusPill tone="neutral" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
                {st.protoFamilyTag}
              </StatusPill>
            </div>
            <div className="flex items-center gap-1.5 shrink-0 font-mono text-[11px]">
              {st.onTogglePin && (
                <button
                  type="button"
                  onClick={st.onTogglePin}
                  aria-pressed={Boolean(st.pinned)}
                  title={st.pinned ? '已固定该线路 · 点击取消固定' : '临时固定该线路以便跨源对比'}
                  aria-label={st.pinned ? `取消固定 ${st.fullLabel}` : `固定 ${st.fullLabel}`}
                  className={`hm-pill-btn size-6 !p-0 ${st.pinned ? 'hm-pill-btn-active' : ''}`}
                >
                  <Pin className={`w-3 h-3 ${st.pinned ? 'fill-current' : ''}`} />
                </button>
              )}
              <span className="text-[var(--hm-muted)]">
                {st.values.length}/{st.sentCount || st.values.length}
              </span>
              <StatusPill tone={st.lossPct > 0 ? 'warn' : 'ok'} className="!px-2 !py-0 h-5 font-mono !text-[10.5px]">
                {st.lossPct.toFixed(2)}%
              </StatusPill>
            </div>
          </div>

          <div className="grid grid-cols-4 gap-1.5 text-[11px]">
            <div className="px-2 py-1 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
              <div className="text-[10px] text-[var(--hm-muted)]">Min</div>
              <div className="font-mono font-medium text-[var(--hm-text)]">
                {st.values.length > 0 ? fmtMs(st.minMs) : '—'}
              </div>
            </div>
            <div className="px-2 py-1 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
              <div className="text-[10px] text-[var(--hm-muted)]">P50</div>
              <div className="font-mono font-medium text-[var(--hm-text)]">
                {st.values.length > 0 ? fmtMs(st.p50Ms) : '—'}
              </div>
            </div>
            <div className="px-2 py-1 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
              <div className="text-[10px] text-[var(--hm-muted)]">Mean</div>
              <div className="font-mono font-semibold text-hm-accent">
                {st.values.length > 0 ? fmtMs(st.meanMs) : '—'}
              </div>
            </div>
            <div className="px-2 py-1 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
              <div className="text-[10px] text-[var(--hm-muted)]">P95</div>
              <div className="font-mono font-semibold text-[var(--hm-text)]">
                {st.values.length > 0 ? fmtMs(st.p95Ms) : '—'}
              </div>
            </div>
            <div className="px-2 py-1 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
              <div className="text-[10px] text-[var(--hm-muted)]">P99</div>
              <div className="font-mono font-medium text-[var(--hm-text)]">
                {st.values.length > 0 ? fmtMs(st.p99Ms) : '—'}
              </div>
            </div>
            <div className="px-2 py-1 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
              <div className="text-[10px] text-[var(--hm-muted)]">Max</div>
              <div className="font-mono font-medium text-[var(--hm-text)]">
                {st.values.length > 0 ? fmtMs(st.maxMs) : '—'}
              </div>
            </div>
            <div className="col-span-2 px-2 py-1 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
              <div className="text-[10px] text-[var(--hm-muted)]">抖动 σ</div>
              <div className="font-mono font-medium text-[var(--hm-muted)]">
                {st.values.length > 0 ? `±${fmtMs(st.stdDevMs, true)}` : '—'}
              </div>
            </div>
          </div>
        </div>
      ))}
    </div>
  );

  const renderDesktopStatsTable = (compact = false) => (
    <div
      className={`hidden md:block overflow-x-auto ${
        compact ? 'max-h-36 overflow-y-auto' : 'pt-1 border-t border-[var(--hm-border)]'
      }`}
    >
      <table className={`w-full hm-table tabular-nums whitespace-nowrap ${compact ? 'text-[11px]' : 'text-xs'}`}>
        <thead className="text-[11px] text-[var(--hm-muted)]">
          <tr>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-2 text-left font-medium rounded-l-lg whitespace-nowrap`}>线路</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-medium whitespace-nowrap`}>有效 / 总包</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-medium whitespace-nowrap`}>PLR</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-medium whitespace-nowrap`}>Min</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-medium whitespace-nowrap`}>P50</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-medium whitespace-nowrap`}>Mean</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-medium whitespace-nowrap`}>P95</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-medium whitespace-nowrap`}>P99</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-medium whitespace-nowrap`}>Max</th>
            <th className={`${compact ? 'py-1.5' : 'py-2'} px-2 text-right font-medium rounded-r-lg whitespace-nowrap`}>抖动 σ</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-[var(--hm-border)]">
          {lineStats.map((st) => (
            <tr
              key={st.key}
              onMouseEnter={onHoverLineKey ? () => onHoverLineKey(st.key) : undefined}
              onMouseLeave={onHoverLineKey ? () => onHoverLineKey(null) : undefined}
              className={onHoverLineKey ? 'hover:bg-hm-accent/[0.05] transition-colors' : undefined}
            >
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-2 font-medium max-w-[320px] whitespace-nowrap`} title={st.fullLabel}>
                <div className="flex items-center gap-1.5 min-w-0">
                  <span className="inline-block w-2 h-2 rounded-full shrink-0" style={{ backgroundColor: st.color }} />
                  {st.onTogglePin ? (
                    <button
                      type="button"
                      onClick={st.onTogglePin}
                      aria-pressed={Boolean(st.pinned)}
                      title={st.pinned ? '已固定该线路 · 点击取消固定' : '固定该线路以便切源后继续对比'}
                      aria-label={st.pinned ? `取消固定 ${st.fullLabel}` : `固定 ${st.fullLabel}`}
                      className={`hm-pill-btn size-5 !p-0 shrink-0 ${
                        st.pinned ? 'hm-pill-btn-active' : 'opacity-65 hover:opacity-100'
                      }`}
                    >
                      <Pin className={`w-2.5 h-2.5 ${st.pinned ? 'fill-current' : ''}`} />
                    </button>
                  ) : (
                    st.pinned && <Pin className="w-3 h-3 text-hm-accent fill-current shrink-0" />
                  )}
                  {st.crossSourceMode && st.sourceAccentColor && st.sourceIATA && (
                    <span
                      className="px-1.5 py-0.5 rounded-full font-mono text-[9.5px] font-semibold border whitespace-nowrap shrink-0 leading-none"
                      style={{
                        borderColor: `${st.sourceAccentColor}55`,
                        backgroundColor: `${st.sourceAccentColor}18`,
                        color: st.sourceAccentColor,
                      }}
                    >
                      源 · {st.sourceIATA}
                    </span>
                  )}
                  <span className="truncate">{st.label}</span>
                  <StatusPill tone="neutral" className="!px-1.5 !py-0 h-4 font-mono !text-[9.5px] whitespace-nowrap shrink-0">
                    {st.protoFamilyTag}
                  </StatusPill>
                </div>
              </td>
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right text-[var(--hm-muted)] font-mono whitespace-nowrap`}>
                {st.values.length} / {st.sentCount || st.values.length}
              </td>
              <td
                className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-mono font-medium whitespace-nowrap ${
                  st.lossPct > 0
                    ? 'text-hm-warn'
                    : 'text-hm-ok'
                }`}
              >
                {st.lossPct.toFixed(2)}%
              </td>
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right whitespace-nowrap`}>{st.values.length > 0 ? fmtMs(st.minMs) : '—'}</td>
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right whitespace-nowrap`}>{st.values.length > 0 ? fmtMs(st.p50Ms) : '—'}</td>
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-semibold text-hm-accent whitespace-nowrap`}>
                {st.values.length > 0 ? fmtMs(st.meanMs) : '—'}
              </td>
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right font-semibold whitespace-nowrap`}>
                {st.values.length > 0 ? fmtMs(st.p95Ms) : '—'}
              </td>
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right whitespace-nowrap`}>{st.values.length > 0 ? fmtMs(st.p99Ms) : '—'}</td>
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-1.5 text-right whitespace-nowrap`}>{st.values.length > 0 ? fmtMs(st.maxMs) : '—'}</td>
              <td className={`${compact ? 'py-1.5' : 'py-2'} px-2 text-right text-[var(--hm-muted)] whitespace-nowrap`}>
                {st.values.length > 0 ? `±${fmtMs(st.stdDevMs, true)}` : '—'}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );

  const renderStatsSection = (compact = false) => (
    <>
      {renderDesktopStatsTable(compact)}
      {renderMobileStatsCards(compact)}
    </>
  );

  const singleHistLineKey = lineStats.length === 1 ? lineStats[0].key : null;
  const cardSurfaceCls = surface === 'subcard' ? 'hm-chart-card' : 'hm-card';
  const containerClassName = embedded
    ? 'space-y-3'
    : `${cardSurfaceCls} p-3.5 sm:p-4 space-y-3 transition-colors duration-150 ${
        pinned
          ? 'border-hm-accent/45 ring-1 ring-hm-focus/20'
          : onHoverLineKey && singleHistLineKey
            ? 'hover:border-hm-accent/35'
            : ''
      }`;

  const containerStyle =
    !embedded && accentColor
      ? ({ borderLeftWidth: 3, borderLeftColor: accentColor } as React.CSSProperties)
      : undefined;

  const exportLegendJson = useMemo(
    () =>
      lineStats.length > 1
        ? JSON.stringify(
            legendEntries
              .filter((e) => !e.hidden)
              .map((e) => ({ label: e.tag ? `${e.shortLabel} (${e.tag})` : e.shortLabel, color: e.color })),
          )
        : undefined,
    [legendEntries, lineStats.length],
  );
  const exportTableJson = useMemo(
    () =>
      lineStats.length > 0
        ? JSON.stringify({
            headers: ['线路', '有效 / 总包', 'PLR', 'Min', 'P50', 'Mean', 'P95', 'P99', 'Max', '抖动 σ'],
            rows: lineStats.map((st) => ({
              dotColor: st.color,
              lossWarn: st.lossPct > 0,
              cells: [
                `${st.label}${st.protoFamilyTag ? ` (${st.protoFamilyTag})` : ''}`,
                `${st.values.length} / ${st.sentCount || st.values.length}`,
                `${st.lossPct.toFixed(2)}%`,
                st.values.length > 0 ? fmtMs(st.minMs) : '—',
                st.values.length > 0 ? fmtMs(st.p50Ms) : '—',
                st.values.length > 0 ? fmtMs(st.meanMs) : '—',
                st.values.length > 0 ? fmtMs(st.p95Ms) : '—',
                st.values.length > 0 ? fmtMs(st.p99Ms) : '—',
                st.values.length > 0 ? fmtMs(st.maxMs) : '—',
                st.values.length > 0 ? `±${fmtMs(st.stdDevMs, true)}` : '—',
              ],
            })),
          })
        : undefined,
    [lineStats],
  );

  return (
    <div
      data-export-chart-card={embedded ? undefined : 'histogram'}
      data-export-title={title || '延迟分布直方图'}
      data-export-accent={!embedded && accentColor ? accentColor : undefined}
      data-export-summary={inlineMetaText || undefined}
      data-export-legend={exportLegendJson}
      data-export-table={exportTableJson}
      className={containerClassName}
      style={containerStyle}
      onMouseEnter={onHoverLineKey && singleHistLineKey ? () => onHoverLineKey(singleHistLineKey) : undefined}
      onMouseLeave={onHoverLineKey ? () => onHoverLineKey(null) : undefined}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          {!embedded && pinned && <Pin className="w-3.5 h-3.5 text-hm-accent fill-current shrink-0" />}
          {title && (
            <h3 className={`${embedded ? 'text-xs' : 'text-sm'} font-semibold tracking-tight truncate max-w-full`}>
              {title}
            </h3>
          )}
          {headerBadges}
          {crossSourceBadges && crossSourceBadges.length > 0 && (
            <div className="flex flex-wrap items-center gap-1">
              {crossSourceBadges.map((b) => (
                <span
                  key={b.id}
                  className="inline-flex items-center gap-1 h-5 px-2 rounded-full border text-[10px] font-medium whitespace-nowrap"
                  style={{
                    borderColor: `${b.color}55`,
                    backgroundColor: `${b.color}16`,
                    color: b.color,
                  }}
                  title={`观测源: ${b.name}${b.iata ? ` (${b.iata})` : ''}`}
                >
                  <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ backgroundColor: b.color }} />
                  <span className="truncate max-w-[130px]">{b.name}</span>
                  {b.iata && <span className="font-mono text-[9.5px] opacity-85">{b.iata}</span>}
                </span>
              ))}
            </div>
          )}
          {inlineMetaText && (
            <span className="text-[11px] font-mono text-[var(--hm-muted)] tabular-nums">
              {inlineMetaText}
            </span>
          )}
        </div>

        {renderToolbar(true)}
      </div>

      {hasData && lineStats.length > 1 && (
        <CompactChartLegend
          items={legendEntries}
          onToggleKey={toggleLegendKey}
          onHoverKey={onHoverLineKey}
        />
      )}

      {!hasData ? (
        <div className="h-44 flex items-center justify-center text-xs text-[var(--hm-muted)]">
          当前时间范围内暂无有效 RTT 样本可绘制直方图
        </div>
      ) : (
        <EChart
          option={chartOpt}
          height={isMobile ? 220 : 240}
          onCategoryRangeSelect={(s, e) => handleDragClipSelect(histogramData.slots, s, e)}
          formatCategoryDragLabel={(s, e) => formatDragClipLabel(histogramData.slots, s, e)}
          onPlotDoubleClick={manualClipRange ? handleResetManualClip : undefined}
        />
      )}

      {/* Grafana 风格统计摘要（PC 10 列表格，移动端卡片化） */}
      {renderStatsSection(false)}

      {/* 全屏直方图弹窗 */}
      <ChartFullscreenModal
        open={fullscreenOpen}
        onClose={() => setFullscreenOpen(false)}
        title={title}
        subtitle={
          fullscreenMetaText ? (
            <span className="font-mono text-[11px] tabular-nums">{fullscreenMetaText}</span>
          ) : undefined
        }
        toolbar={renderToolbar(false)}
        footer={renderStatsSection(true)}
      >
        <div className="flex-1 min-h-0 w-full flex flex-col gap-2">
          {lineStats.length > 1 && (
            <CompactChartLegend items={legendEntries} onToggleKey={toggleLegendKey} />
          )}
          <div className="flex-1 min-h-0 w-full">
            {fullscreenChartOpt && fullscreenHistogramData ? (
              <EChart
                option={fullscreenChartOpt}
                height="100%"
                onCategoryRangeSelect={(s, e) => handleDragClipSelect(fullscreenHistogramData.slots, s, e)}
                formatCategoryDragLabel={(s, e) => formatDragClipLabel(fullscreenHistogramData.slots, s, e)}
                onPlotDoubleClick={manualClipRange ? handleResetManualClip : undefined}
              />
            ) : (
              <div className="h-full flex items-center justify-center text-xs text-[var(--hm-muted)]">
                当前时间范围内暂无有效 RTT 样本可绘制直方图
              </div>
            )}
          </div>
        </div>
      </ChartFullscreenModal>
    </div>
  );
};

export const LatencyHistogram = React.memo(LatencyHistogramInner);
LatencyHistogram.displayName = 'LatencyHistogram';
