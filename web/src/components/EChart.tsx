import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Maximize2 } from 'lucide-react';
import { echarts, type ECharts, type EChartsCoreOption } from '../utils/echartsCore';
import { ChartFullscreenModal } from './ChartFullscreenModal';
import { useCoarsePointer, useIsMobile } from '../hooks/useMediaQuery';
import { useIsDarkTheme } from './ui/GlassPrimitives';

export interface EChartProps {
  option: EChartsCoreOption;
  height?: number | string;
  className?: string;
  /** 可选：接收底层 ECharts 实例引用（用于 dispatchAction 高亮等零重渲染交互） */
  chartRef?: React.MutableRefObject<ECharts | null>;
  /** 为 true 时使用 merge 更新避免整图闪烁（适合定时刷新地图/流式图） */
  merge?: boolean;
  /** 当该键值变化时强制先 clear() 全部图层并同步非 merge 重绘（根治地图切换地区/复位视野时的路径残影拖影） */
  clearOnKey?: string | number;
  /** 图表元素点击回调（支持地图飞线 / 节点散点交互） */
  onChartClick?: (params: any) => void;
  /** 图表元素悬停移入回调（支持地图同地区多目标悬停微展开等交互） */
  onChartMouseOver?: (params: any) => void;
  /** 图表元素悬停移出回调 */
  onChartMouseOut?: (params: any) => void;
  /** 鼠标移出整个图表画布回调 */
  onChartGlobalOut?: () => void;
  /** 地图缩放或平移交互回调（用于保护用户漫游后的相机视角不被数据刷新覆盖，同时可获取最新 zoom） */
  onGeoRoam?: (info?: { zoom?: number }) => void;
  /** Grafana 风格：在时间轴图表绘图区横向拖动框选后触发，回调选中的 [fromMs, toMs] */
  onTimeRangeSelect?: (fromMs: number, toMs: number) => void;
  /** 分类横轴（如延迟分布直方图）：在绘图区横向拖动框选后触发，回调选中的起止槽位索引 [startIdx, endIdx] */
  onCategoryRangeSelect?: (startIdx: number, endIdx: number) => void;
  /** 分类横轴拖拽框选时实时格式化顶部悬浮读数标签 */
  formatCategoryDragLabel?: (startIdx: number, endIdx: number) => string;
  /** 双击图表绘图区回调（例如双击直方图快速重置手动削峰） */
  onPlotDoubleClick?: () => void;
  /** 全屏触控 dataZoom 缩放后上报当前可见时间窗口 [fromMs, toMs] */
  onDataZoomRange?: (range: { fromMs: number; toMs: number } | null) => void;
  /** ECharts 联动分组名（同组多个图表悬停时自动同步十字准星） */
  group?: string;
  /** 是否在右上角提供一键全屏高清查看按钮（自动增强坐标轴与次级网格精细度） */
  allowFullscreen?: boolean;
  /** 全屏按钮位置覆盖类（例如双 Y 轴图表可微调避让右上刻度） */
  fullscreenButtonClassName?: string;
  /** 全屏弹窗受控开关（不传则内部自管理） */
  fullscreenOpen?: boolean;
  onFullscreenOpenChange?: (open: boolean) => void;
  /** 全屏弹窗标题 */
  fullscreenTitle?: React.ReactNode;
  /** 全屏弹窗副标题 */
  fullscreenSubtitle?: React.ReactNode;
  /** 全屏弹窗顶栏自定义工具条 */
  fullscreenToolbar?: React.ReactNode;
  /** 全屏弹窗底栏内容 */
  fullscreenFooter?: React.ReactNode;
  /** 全屏弹窗移动端底部额外操作槽位 */
  fullscreenMobileActions?: React.ReactNode;
  /** 全屏弹窗加载提示 */
  fullscreenLoading?: boolean;
  /** 全屏弹窗无数据占位文案（仅在 option 为空时展示） */
  fullscreenEmptyText?: string;
}

function fmtDragClock(ms: number): string {
  const d = new Date(ms);
  const p = (n: number) => String(n).padStart(2, '0');
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

function fmtDragSpan(ms: number): string {
  const sec = Math.max(1, Math.round(ms / 1000));
  if (sec < 60) return `${sec}s`;
  const min = Math.floor(sec / 60);
  if (min < 60) {
    const remS = sec % 60;
    return remS > 0 && min < 10 ? `${min}m ${remS}s` : `${min}m`;
  }
  const hr = Math.floor(min / 60);
  const remM = min % 60;
  if (hr < 48) return remM > 0 ? `${hr}h ${remM}m` : `${hr}h`;
  const day = Math.floor(hr / 24);
  const remH = hr % 24;
  return remH > 0 ? `${day}d ${remH}h` : `${day}d`;
}

function stripBackdropFilterCss(css: string): string {
  return css.replace(/(?:-webkit-)?backdrop-filter\s*:[^;]*;?/gi, '');
}

function buildAxisSignature(raw: any): string {
  const fmtAxis = (ax: any) => {
    if (!ax || typeof ax !== 'object') return 'none';
    const type = ax.type || 'category';
    const hasMin = ax.min !== undefined ? '1' : '0';
    const hasMax = ax.max !== undefined ? '1' : '0';
    const hasInt = ax.interval !== undefined ? '1' : '0';
    return `${type}:${hasMin}${hasMax}${hasInt}`;
  };
  const x = Array.isArray(raw?.xAxis) ? raw.xAxis.map(fmtAxis).join(',') : fmtAxis(raw?.xAxis);
  const y = Array.isArray(raw?.yAxis) ? raw.yAxis.map(fmtAxis).join(',') : fmtAxis(raw?.yAxis);
  const g = Array.isArray(raw?.grid) ? raw.grid.length : raw?.grid ? 1 : 0;
  const dz = Array.isArray(raw?.dataZoom) ? raw.dataZoom.length : raw?.dataZoom ? 1 : 0;
  return `x[${x}]|y[${y}]|g:${g}|dz:${dz}`;
}

function buildCoordTypeSignature(seriesList: any[]): string {
  return seriesList
    .map(
      (s: any) =>
        `${s?.type || ''}:${s?.coordinateSystem || ''}:${s?.xAxisIndex ?? 0}:${s?.yAxisIndex ?? 0}`
    )
    .join('|');
}

function getTimeXAxisIndices(raw: any): number[] {
  if (!raw || typeof raw !== 'object') return [];
  const x = raw.xAxis;
  if (Array.isArray(x)) {
    const indices: number[] = [];
    x.forEach((ax, idx) => {
      if (ax && ax.type === 'time') indices.push(idx);
    });
    return indices;
  }
  return x && x.type === 'time' ? [0] : [];
}

interface ZoomChange {
  dataZoomId?: string | string[];
  dataZoomIndex?: number | number[];
  start?: number;
  end?: number;
}

// 滑条直接上报区间，inside 手势经 batch 上报。按缩放组件的绑定顺序读取实际时间轴，
// 避免对整份 option（含数万散点）做深拷贝，也避免用百分比推算时间产生偏差。
function readZoomTimeRange(chart: ECharts, event: ZoomChange & { batch?: ZoomChange[] }) {
  const model = (chart as any).getModel?.();
  if (!model) return;
  for (const change of event.batch?.length ? event.batch : [event]) {
    const zooms = model.findComponents({ mainType: 'dataZoom', query: change });
    for (const zoom of zooms) {
      const indices: number[] = [];
      zoom.eachTargetAxis((dim: string, index: number) => {
        if (dim === 'x') indices.push(index);
      });
      for (const index of indices) {
        const axis = model.getComponent('xAxis', index)?.axis;
        if (axis?.type !== 'time') continue;
        // 联动批次和 minSpan/maxSpan 可能修正事件里的百分比，按最终生效范围判断是否复位。
        const start = zoom.get('start') ?? change.start;
        const end = zoom.get('end') ?? change.end;
        if (start <= 0.5 && end >= 99.5) return null;
        const extent = axis.scale.getExtent();
        const fromMs = Math.round(extent[0]);
        const toMs = Math.round(extent[1]);
        if (Number.isFinite(fromMs) && Number.isFinite(toMs) && fromMs > 1_000_000_000_000 && toMs - fromMs >= 10_000) {
          return { fromMs, toMs };
        }
      }
    }
  }
}

function reserveGridBottomForSlider(grid: any, minReserve = 46): any {
  const adjustValue = (val: unknown): number | string => {
    if (typeof val === 'number' && Number.isFinite(val)) {
      return Math.max(val, minReserve);
    }
    if (typeof val === 'string') {
      const pxMatch = val.trim().match(/^(\d+(?:\.\d+)?)px$/);
      if (pxMatch) return Math.max(parseFloat(pxMatch[1]), minReserve);
      const pctMatch = val.trim().match(/^(\d+(?:\.\d+)?)%$/);
      if (pctMatch) return `${Math.max(parseFloat(pctMatch[1]), 14)}%`;
    }
    return minReserve;
  };

  if (Array.isArray(grid)) {
    const numericBottoms = grid
      .map((g) => (g && typeof g.bottom === 'number' && Number.isFinite(g.bottom) ? g.bottom : null))
      .filter((v): v is number => v !== null);
    const minBottom = numericBottoms.length > 0 ? Math.min(...numericBottoms) : 0;
    const liftDelta = minBottom < minReserve ? minReserve - minBottom : 0;

    return grid.map((g) => {
      if (!g || typeof g !== 'object') return g;
      if (typeof g.bottom === 'number' && Number.isFinite(g.bottom)) {
        return { ...g, bottom: g.bottom + liftDelta };
      }
      if (g.bottom !== undefined) {
        return { ...g, bottom: adjustValue(g.bottom) };
      }
      if (g.height === undefined) {
        return { ...g, bottom: minReserve };
      }
      return g;
    });
  }

  if (grid && typeof grid === 'object') {
    return { ...grid, bottom: adjustValue(grid.bottom) };
  }
  return grid;
}

// Canvas 无法解析 CSS 变量。这里只定义坐标、提示和交互层的颜色，数据系列由各观测视图决定。
const CHART_COLORS = {
  light: {
    text: '#0E2139',
    legend: '#324961',
    tick: '#596E86',
    muted: '#637289',
    axis: 'rgba(48, 82, 117, 0.24)',
    grid: 'rgba(48, 82, 117, 0.115)',
    minor: 'rgba(48, 82, 117, 0.05)',
    pointer: 'rgba(0, 105, 145, 0.65)',
    selection: 'rgba(0, 125, 166, 0.12)',
    handle: '#08799B',
    tooltip: 'rgba(255, 255, 255, 0.98)',
    border: 'rgba(30, 62, 96, 0.16)',
  },
  dark: {
    text: '#EFF4FC',
    legend: '#C7D7E8',
    tick: '#9FB2C7',
    muted: '#778FA9',
    axis: 'rgba(163, 195, 226, 0.30)',
    grid: 'rgba(163, 195, 226, 0.145)',
    minor: 'rgba(163, 195, 226, 0.06)',
    pointer: 'rgba(113, 217, 249, 0.70)',
    selection: 'rgba(79, 205, 244, 0.16)',
    handle: '#60D6FA',
    tooltip: 'rgba(16, 34, 56, 0.98)',
    border: 'rgba(163, 195, 226, 0.24)',
  },
};

// 保留自定义提示内容和触屏策略，同时统一主机、烟雾图及直方图原有的中性底色。
const DEFAULT_TOOLTIP_BACKGROUNDS = new Set([
  '#0f172a', '#ffffff',
  'rgba(255, 255, 255, 0.96)', 'rgba(15, 23, 42, 0.96)',
  'rgba(255, 255, 255, 0.95)', 'rgba(15, 20, 32, 0.94)',
  'rgba(255, 255, 255, 0.72)', 'rgba(15, 20, 32, 0.72)',
]);

function adaptOptionForDeviceAndTheme(raw: any, light: boolean, isCoarse: boolean): any {
  if (!raw || typeof raw !== 'object') return raw;
  const colors = light ? CHART_COLORS.light : CHART_COLORS.dark;

  const adaptPointer = (pointer: any) => {
    if (pointer?.show === false) return pointer;
    const next = { ...pointer, lineStyle: { ...pointer?.lineStyle, color: colors.pointer } };
    if (pointer?.type === 'shadow') {
      next.shadowStyle = { ...pointer.shadowStyle, color: colors.selection };
    }
    if (pointer?.type === 'cross') {
      next.crossStyle = { ...pointer.crossStyle, color: colors.pointer };
    }
    if (pointer?.label && pointer.label.show !== false) {
      next.label = { ...pointer.label, backgroundColor: '#0E2139', color: '#FFDC84', borderRadius: 4 };
    }
    return next;
  };

  const adaptTooltip = (tt: any) => {
    if (!tt || typeof tt !== 'object') return tt;
    const next: any = { ...tt };
    if (next.confine === undefined) {
      next.confine = true;
    }
    if (isCoarse && next.triggerOn === undefined) {
      next.triggerOn = 'click';
    }
    if (next.trigger === 'axis') next.axisPointer = adaptPointer(next.axisPointer);
    const standard = !next.backgroundColor || DEFAULT_TOOLTIP_BACKGROUNDS.has(next.backgroundColor);
    if (standard) {
      next.backgroundColor = colors.tooltip;
      next.borderColor = colors.border;
      next.borderWidth = next.borderWidth ?? 1;
      next.padding = next.padding ?? [8, 11];
      next.textStyle = {
        ...next.textStyle,
        color: colors.text,
        fontSize: next.textStyle?.fontSize ?? 11,
      };
    }
    const css = typeof next.extraCssText === 'string' ? stripBackdropFilterCss(next.extraCssText) : '';
    const surface = 'border-radius:10px;box-shadow:var(--hm-shadow-float);font-variant-numeric:tabular-nums;' +
      (next.enterable ? '' : 'pointer-events:none;');
    next.extraCssText = standard ? `${css};${surface}` : `${surface}${css}`;
    return next;
  };

  const out: any = { ...raw };
  if (Array.isArray(out.tooltip)) {
    out.tooltip = out.tooltip.map(adaptTooltip);
  } else if (out.tooltip && typeof out.tooltip === 'object') {
    out.tooltip = adaptTooltip(out.tooltip);
  }

  if (out.axisPointer) out.axisPointer = adaptPointer(out.axisPointer);
  const cloneAxis = (ax: any) => {
    if (!ax || typeof ax !== 'object') return ax;
    return {
      ...ax,
      axisLabel: {
        ...ax.axisLabel,
        color: typeof ax.axisLabel?.color === 'function' ? ax.axisLabel.color : colors.tick,
      },
      nameTextStyle: { ...ax.nameTextStyle, color: colors.tick },
      axisLine: { ...ax.axisLine, lineStyle: { ...ax.axisLine?.lineStyle, color: colors.axis } },
      splitLine: { ...ax.splitLine, lineStyle: { ...ax.splitLine?.lineStyle, color: colors.grid } },
      ...(ax.minorSplitLine && {
        minorSplitLine: { ...ax.minorSplitLine, lineStyle: { ...ax.minorSplitLine.lineStyle, color: colors.minor } },
      }),
      ...(ax.axisPointer && { axisPointer: adaptPointer(ax.axisPointer) }),
    };
  };
  if (Array.isArray(out.xAxis)) out.xAxis = out.xAxis.map(cloneAxis);
  else if (out.xAxis) out.xAxis = cloneAxis(out.xAxis);
  if (Array.isArray(out.yAxis)) out.yAxis = out.yAxis.map(cloneAxis);
  else if (out.yAxis) out.yAxis = cloneAxis(out.yAxis);
  const adaptLegend = (legend: any) => ({
    ...legend,
    textStyle: { ...legend.textStyle, color: colors.legend },
    inactiveColor: colors.muted,
    pageIconColor: colors.handle,
    pageIconInactiveColor: colors.axis,
    pageTextStyle: { ...legend.pageTextStyle, color: colors.tick },
  });
  if (Array.isArray(out.legend)) out.legend = out.legend.map(adaptLegend);
  else if (out.legend) out.legend = adaptLegend(out.legend);

  const adaptZoom = (zoom: any) => zoom?.type !== 'slider' ? zoom : {
    ...zoom,
    borderColor: colors.border,
    backgroundColor: colors.minor,
    fillerColor: colors.selection,
    handleStyle: { ...zoom.handleStyle, color: colors.handle, borderColor: colors.handle },
    moveHandleStyle: { ...zoom.moveHandleStyle, color: colors.handle },
    textStyle: { ...zoom.textStyle, color: colors.tick },
  };
  if (Array.isArray(out.dataZoom)) out.dataZoom = out.dataZoom.map(adaptZoom);
  else if (out.dataZoom) out.dataZoom = adaptZoom(out.dataZoom);
  return out;
}

// 通用图表进入全屏时自动精细化：增加 Y 轴刻度密度、柔和次级网格线与双轴精准十字准星；
// 触屏时间轴图表在全屏时自动注入 inside + slider dataZoom 以支持双指缩放和平移
function enhanceOptionForFullscreen(raw: any, enableTouchZoom: boolean): any {
  if (!raw || typeof raw !== 'object') return raw;
  const enhanceLabel = (label: any) => ({
    hideOverlap: true,
    ...label,
    fontSize: Math.max(11, label?.fontSize ?? 11),
  });
  const enhanceY = (ax: any) => {
    if (!ax || typeof ax !== 'object' || ax.show === false) return ax;
    return {
      ...ax,
      splitNumber: ax.splitNumber ?? 10,
      minorTick: { show: true, splitNumber: 2, length: 3 },
      minorSplitLine: { show: ax.splitLine?.show !== false, ...ax.minorSplitLine },
      axisLabel: enhanceLabel(ax.axisLabel),
    };
  };
  const enhanceX = (ax: any) => {
    if (!ax || typeof ax !== 'object' || ax.show === false) return ax;
    return {
      ...ax,
      splitNumber: ax.type === 'time' ? (ax.splitNumber ?? 12) : ax.splitNumber,
      axisLabel: enhanceLabel(ax.axisLabel),
    };
  };

  const out: any = { ...raw };
  if (Array.isArray(out.yAxis)) out.yAxis = out.yAxis.map(enhanceY);
  else if (out.yAxis) out.yAxis = enhanceY(out.yAxis);
  if (Array.isArray(out.xAxis)) out.xAxis = out.xAxis.map(enhanceX);
  else if (out.xAxis) out.xAxis = enhanceX(out.xAxis);

  if (out.tooltip && typeof out.tooltip === 'object' && out.tooltip.trigger === 'axis') {
    out.tooltip = {
      ...out.tooltip,
      axisPointer: {
        ...(out.tooltip.axisPointer || {}),
        type: out.tooltip.axisPointer?.type === 'shadow' ? 'shadow' : 'cross',
        label: {
          fontSize: 11,
          ...(out.tooltip.axisPointer?.label || {}),
        },
      },
    };
  }

  const timeXIndices = getTimeXAxisIndices(out);
  if (enableTouchZoom && timeXIndices.length > 0 && !out.dataZoom) {
    out.dataZoom = [
      { type: 'inside', xAxisIndex: timeXIndices, filterMode: 'none' },
      {
        type: 'slider',
        xAxisIndex: timeXIndices,
        height: 22,
        bottom: 4,
        filterMode: 'none',
        textStyle: { fontSize: 10 },
      },
    ];
    if (out.grid) {
      out.grid = reserveGridBottomForSlider(out.grid, 46);
    }
  }
  return out;
}

const EChartInner: React.FC<EChartProps> = ({
  option,
  height = 260,
  className = '',
  chartRef,
  merge = false,
  clearOnKey,
  onChartClick,
  onChartMouseOver,
  onChartMouseOut,
  onChartGlobalOut,
  onGeoRoam,
  onTimeRangeSelect,
  onCategoryRangeSelect,
  formatCategoryDragLabel,
  onPlotDoubleClick,
  onDataZoomRange,
  group,
  allowFullscreen = false,
  fullscreenButtonClassName,
  fullscreenOpen: controlledFullscreenOpen,
  onFullscreenOpenChange,
  fullscreenTitle = '图表详情',
  fullscreenSubtitle,
  fullscreenToolbar,
  fullscreenFooter,
  fullscreenMobileActions,
  fullscreenLoading = false,
  fullscreenEmptyText,
}) => {
  const isCoarse = useCoarsePointer();
  const isMobile = useIsMobile();
  const ref = useRef<HTMLDivElement>(null);
  const overlayRef = useRef<HTMLDivElement>(null);
  const labelRef = useRef<HTMLDivElement>(null);
  const instRef = useRef<ECharts | null>(null);
  const hasInitOptionRef = useRef(false);
  const lastLightRef = useRef<boolean | null>(null);
  const lastCoarseRef = useRef<boolean | null>(null);
  const lastSeriesSigRef = useRef<string>('');
  const lastCoordSigRef = useRef<string>('');
  const lastAxisSigRef = useRef<string>('');
  const lastClearKeyRef = useRef<string | number | undefined>(clearOnKey);
  const externalChartRef = useRef<React.MutableRefObject<ECharts | null> | undefined>(chartRef);
  const clickHandlerRef = useRef<((params: any) => void) | undefined>(onChartClick);
  const mouseOverHandlerRef = useRef<((params: any) => void) | undefined>(onChartMouseOver);
  const mouseOutHandlerRef = useRef<((params: any) => void) | undefined>(onChartMouseOut);
  const globalOutHandlerRef = useRef<(() => void) | undefined>(onChartGlobalOut);
  const roamHandlerRef = useRef<((info?: { zoom?: number }) => void) | undefined>(onGeoRoam);
  const timeSelectHandlerRef = useRef<((fromMs: number, toMs: number) => void) | undefined>(onTimeRangeSelect);
  const catSelectHandlerRef = useRef<((startIdx: number, endIdx: number) => void) | undefined>(onCategoryRangeSelect);
  const catLabelFormatterRef = useRef<((startIdx: number, endIdx: number) => string) | undefined>(formatCategoryDragLabel);
  const plotDblClickHandlerRef = useRef<(() => void) | undefined>(onPlotDoubleClick);
  const dataZoomHandlerRef = useRef<((range: { fromMs: number; toMs: number } | null) => void) | undefined>(onDataZoomRange);
  const light = !useIsDarkTheme();
  const colors = light ? CHART_COLORS.light : CHART_COLORS.dark;
  const [hasEnteredView, setHasEnteredView] = useState<boolean>(
    () => typeof window === 'undefined' || typeof IntersectionObserver === 'undefined'
  );
  const [internalFullscreenOpen, setInternalFullscreenOpen] = useState(false);
  const [pendingZoomRange, setPendingZoomRange] = useState<{ fromMs: number; toMs: number } | null>(null);

  const fullscreenOpen = controlledFullscreenOpen !== undefined ? controlledFullscreenOpen : internalFullscreenOpen;
  const setFullscreenOpen = (next: boolean) => {
    if (!next) setPendingZoomRange(null);
    if (onFullscreenOpenChange) onFullscreenOpenChange(next);
    else setInternalFullscreenOpen(next);
  };

  const enableTouchFullscreenZoom = Boolean((isCoarse || isMobile) && onTimeRangeSelect);

  const fullscreenOption = useMemo(
    () => (fullscreenOpen ? enhanceOptionForFullscreen(option, enableTouchFullscreenZoom) : option),
    [fullscreenOpen, option, enableTouchFullscreenZoom]
  );

  useEffect(() => {
    clickHandlerRef.current = onChartClick;
  }, [onChartClick]);

  useEffect(() => {
    mouseOverHandlerRef.current = onChartMouseOver;
  }, [onChartMouseOver]);

  useEffect(() => {
    mouseOutHandlerRef.current = onChartMouseOut;
  }, [onChartMouseOut]);

  useEffect(() => {
    globalOutHandlerRef.current = onChartGlobalOut;
  }, [onChartGlobalOut]);

  useEffect(() => {
    roamHandlerRef.current = onGeoRoam;
  }, [onGeoRoam]);

  useEffect(() => {
    timeSelectHandlerRef.current = onTimeRangeSelect;
  }, [onTimeRangeSelect]);

  useEffect(() => {
    catSelectHandlerRef.current = onCategoryRangeSelect;
  }, [onCategoryRangeSelect]);

  useEffect(() => {
    catLabelFormatterRef.current = formatCategoryDragLabel;
  }, [formatCategoryDragLabel]);

  useEffect(() => {
    plotDblClickHandlerRef.current = onPlotDoubleClick;
  }, [onPlotDoubleClick]);

  useEffect(() => {
    dataZoomHandlerRef.current = onDataZoomRange;
  }, [onDataZoomRange]);

  useEffect(() => {
    const prevRef = externalChartRef.current;
    if (prevRef && prevRef !== chartRef) {
      prevRef.current = null;
    }
    externalChartRef.current = chartRef;
    if (chartRef) {
      chartRef.current = instRef.current;
    }
  }, [chartRef]);

  useEffect(() => {
    if (hasEnteredView) return;
    const el = ref.current;
    if (!el) return;
    if (typeof IntersectionObserver === 'undefined') {
      setHasEnteredView(true);
      return;
    }
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setHasEnteredView(true);
          io.disconnect();
        }
      },
      { rootMargin: '240px 0px' }
    );
    io.observe(el);
    return () => io.disconnect();
  }, [hasEnteredView]);

  useEffect(() => {
    if (!hasEnteredView || !ref.current) return;
    const el = ref.current;
    const dpr = typeof window !== 'undefined' ? Math.min(2, window.devicePixelRatio || 1) : 1;
    const chart = echarts.init(el, undefined, { renderer: 'canvas', devicePixelRatio: dpr });
    instRef.current = chart;
    if (externalChartRef.current) {
      externalChartRef.current.current = chart;
    }
    if (group) {
      chart.group = group;
      echarts.connect(group);
    }
    hasInitOptionRef.current = false;
    chart.on('click', (params: any) => {
      clickHandlerRef.current?.(params);
    });
    chart.on('mouseover', (params: any) => {
      mouseOverHandlerRef.current?.(params);
    });
    chart.on('mouseout', (params: any) => {
      mouseOutHandlerRef.current?.(params);
    });
    chart.on('globalout', () => {
      globalOutHandlerRef.current?.();
    });
    chart.on('georoam', () => {
      let zoom: number | undefined;
      try {
        const opt = chart.getOption() as any;
        const g = Array.isArray(opt?.geo) ? opt.geo[0] : opt?.geo;
        if (typeof g?.zoom === 'number' && Number.isFinite(g.zoom)) {
          zoom = g.zoom;
        }
      } catch {
        // 忽略读取失败
      }
      roamHandlerRef.current?.({ zoom });
    });
    chart.on('datazoom', (event: any) => {
      if (!dataZoomHandlerRef.current) return;
      try {
        const range = readZoomTimeRange(chart, event);
        if (range !== undefined) dataZoomHandlerRef.current(range);
      } catch {
        // 忽略读取失败
      }
    });
    let resizeTimer: number | null = null;
    let resizeRaf: number | null = null;
    const scheduleResize = () => {
      if (resizeTimer !== null) window.clearTimeout(resizeTimer);
      resizeTimer = window.setTimeout(() => {
        resizeTimer = null;
        if (resizeRaf !== null) window.cancelAnimationFrame(resizeRaf);
        resizeRaf = window.requestAnimationFrame(() => {
          resizeRaf = null;
          if (chart.isDisposed?.()) return;
          const { clientWidth, clientHeight } = el;
          if (!clientWidth || !clientHeight) return;
          // ResizeObserver 首次订阅和容器布局回弹时，尺寸可能与当前画布完全一致。
          if (clientWidth === chart.getWidth() && clientHeight === chart.getHeight()) return;
          chart.resize();
        });
      }, 60);
    };
    const ro = new ResizeObserver(scheduleResize);
    ro.observe(el);
    return () => {
      if (resizeTimer !== null) window.clearTimeout(resizeTimer);
      if (resizeRaf !== null) window.cancelAnimationFrame(resizeRaf);
      ro.disconnect();
      if (externalChartRef.current && externalChartRef.current.current === chart) {
        externalChartRef.current.current = null;
      }
      chart.dispose();
      instRef.current = null;
      hasInitOptionRef.current = false;
      lastSeriesSigRef.current = '';
      lastCoordSigRef.current = '';
      lastAxisSigRef.current = '';
    };
  }, [hasEnteredView]);

  useEffect(() => {
    const chart = instRef.current;
    if (!chart) return;
    if (group) {
      chart.group = group;
      echarts.connect(group);
    } else if (chart.group) {
      chart.group = '';
    }
  }, [group, hasEnteredView]);

  useEffect(() => {
    if (!hasEnteredView || !instRef.current) return;
    const adapted = adaptOptionForDeviceAndTheme(option, light, isCoarse);
    const themeChanged = lastLightRef.current !== null && lastLightRef.current !== light;
    const coarseChanged = lastCoarseRef.current !== null && lastCoarseRef.current !== isCoarse;
    const clearKeyChanged = hasInitOptionRef.current && lastClearKeyRef.current !== clearOnKey;
    const seriesList = Array.isArray((adapted as any)?.series)
      ? (adapted as any).series
      : (adapted as any)?.series
        ? [(adapted as any).series]
        : [];
    const seriesSig = seriesList
      .map((s: any, idx: number) => {
        const hasML = s?.markLine?.data?.length ? '1' : '0';
        const hasMA = s?.markArea?.data?.length ? '1' : '0';
        return `${s?.type || ''}:${s?.id ?? s?.name ?? idx}:${hasML}${hasMA}`;
      })
      .join('|');
    const coordSig = buildCoordTypeSignature(seriesList);
    const axisSig = buildAxisSignature(adapted);
    const seriesStructureChanged =
      hasInitOptionRef.current && lastSeriesSigRef.current !== '' && lastSeriesSigRef.current !== seriesSig;
    const coordStructureChanged =
      hasInitOptionRef.current && lastCoordSigRef.current !== '' && lastCoordSigRef.current !== coordSig;
    const axisStructureChanged =
      hasInitOptionRef.current && lastAxisSigRef.current !== '' && lastAxisSigRef.current !== axisSig;

    const shouldClear =
      hasInitOptionRef.current &&
      (clearKeyChanged || themeChanged || coordStructureChanged);

    if (shouldClear) {
      instRef.current.clear();
    }

    const canIncremental =
      hasInitOptionRef.current &&
      !clearKeyChanged &&
      !themeChanged &&
      !coarseChanged &&
      !coordStructureChanged &&
      (merge || (!seriesStructureChanged && !axisStructureChanged));

    if (canIncremental) {
      instRef.current.setOption(adapted, {
        notMerge: false,
        replaceMerge: merge ? undefined : ['series'],
        lazyUpdate: true,
      });
    } else {
      instRef.current.setOption(adapted, {
        notMerge: true,
        lazyUpdate: !shouldClear && hasInitOptionRef.current,
      });
    }
    hasInitOptionRef.current = true;
    lastLightRef.current = light;
    lastCoarseRef.current = isCoarse;
    lastSeriesSigRef.current = seriesSig;
    lastCoordSigRef.current = coordSig;
    lastAxisSigRef.current = axisSig;
    lastClearKeyRef.current = clearOnKey;
  }, [option, merge, clearOnKey, light, isCoarse, hasEnteredView]);

  // Grafana 风格横向拖拽框选（同时支持时间轴选区与分类轴直方图手动削峰；零 React 重渲染，ESC 取消，支持触屏横滑）
  const dragEnabled = Boolean(onTimeRangeSelect || onCategoryRangeSelect);
  useEffect(() => {
    const el = ref.current;
    if (!el || !dragEnabled) return;

    let active = false;
    let moved = false;
    let dragMode: 'time' | 'category' = 'time';
    let startX = 0;
    let startY = 0;
    let curX = 0;
    let touchLocked: 'none' | 'horizontal' | 'vertical' = 'none';
    let gridRect = { x: 0, y: 0, width: 0, height: 0 };

    const hideOverlay = () => {
      if (overlayRef.current) overlayRef.current.style.display = 'none';
      if (labelRef.current) labelRef.current.style.display = 'none';
    };

    const resolveGridRect = (chart: ECharts, containerW: number, containerH: number) => {
      try {
        const comp = (chart as any).getModel?.()?.getComponent?.('grid', 0);
        const r = comp?.coordinateSystem?.getRect?.();
        if (r && r.width > 10 && r.height > 10) {
          return { x: r.x, y: r.y, width: r.width, height: r.height };
        }
      } catch {
        // 回落容器默认留白
      }
      return { x: 48, y: 12, width: Math.max(10, containerW - 60), height: Math.max(10, containerH - 40) };
    };

    // 直接读当前分类轴的原始槽位，保留压缩空桶和刷新后的实际长度。
    const getCategoryCount = (chart: ECharts): number =>
      (chart as any).getModel?.()?.getComponent('xAxis', 0)?.getCategories?.(true)?.length ?? 0;

    const pxToCategoryRange = (chart: ECharts, x1: number, x2: number): [number, number] | null => {
      const catCount = getCategoryCount(chart);
      if (catCount <= 0 || gridRect.width <= 0) return null;
      const fracL = Math.max(0, Math.min(1, (Math.min(x1, x2) - gridRect.x) / gridRect.width));
      const fracR = Math.max(0, Math.min(1, (Math.max(x1, x2) - gridRect.x) / gridRect.width));
      const startIdx = Math.max(0, Math.min(catCount - 1, Math.floor(fracL * catCount)));
      const endIdx = Math.max(startIdx, Math.min(catCount - 1, Math.ceil(fracR * catCount) - 1));
      return [startIdx, endIdx];
    };

    const pxToTs = (chart: ECharts, px: number): number | null => {
      try {
        const val = chart.convertFromPixel({ xAxisIndex: 0 }, px);
        if (typeof val === 'number' && Number.isFinite(val) && val > 1_000_000_000_000) {
          return val;
        }
      } catch {
        // 非时间轴或尚未就绪
      }
      return null;
    };

    const cleanup = () => {
      active = false;
      moved = false;
      touchLocked = 'none';
      hideOverlay();
      window.removeEventListener('mousemove', onMouseMove);
      window.removeEventListener('mouseup', onMouseUp);
      window.removeEventListener('keydown', onKeyDown);
    };

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        cleanup();
      }
    };

    const updateDragVisual = (rawClientX: number) => {
      if (!active || !instRef.current || !ref.current) return;
      const bounds = ref.current.getBoundingClientRect();
      const rawX = rawClientX - bounds.left;
      curX = Math.max(gridRect.x, Math.min(gridRect.x + gridRect.width, rawX));
      const left = Math.min(startX, curX);
      const width = Math.abs(curX - startX);
      if (width < 6) {
        moved = false;
        hideOverlay();
        return;
      }
      moved = true;
      if (overlayRef.current) {
        overlayRef.current.style.display = 'block';
        overlayRef.current.style.left = `${left}px`;
        overlayRef.current.style.top = `${gridRect.y}px`;
        overlayRef.current.style.width = `${width}px`;
        overlayRef.current.style.height = `${gridRect.height}px`;
      }
      if (!labelRef.current) return;
      let text = '';
      if (dragMode === 'time') {
        const t1 = pxToTs(instRef.current, left);
        const t2 = pxToTs(instRef.current, left + width);
        if (t1 !== null && t2 !== null) {
          const f = Math.min(t1, t2);
          const t = Math.max(t1, t2);
          text = `${fmtDragClock(f)} ~ ${fmtDragClock(t)} (${fmtDragSpan(t - f)})`;
        }
      } else {
        const range = pxToCategoryRange(instRef.current, left, left + width);
        if (range) {
          text = catLabelFormatterRef.current
            ? catLabelFormatterRef.current(range[0], range[1])
            : `区间 #${range[0] + 1} ~ #${range[1] + 1}`;
        }
      }
      if (text) {
        labelRef.current.textContent = text;
        labelRef.current.style.display = 'block';
        const centerX = left + width / 2;
        // 与读数框最大宽度 224px 对应，贴边框选时也能读全时段，不额外触发布局测量。
        const inset = Math.min(116, bounds.width / 2);
        const clampedCenter = Math.max(inset, Math.min(bounds.width - inset, centerX));
        labelRef.current.style.left = `${clampedCenter}px`;
        labelRef.current.style.top = `${Math.max(2, gridRect.y + 4)}px`;
      } else {
        labelRef.current.style.display = 'none';
      }
    };

    const commitDrag = () => {
      if (!active) return;
      const chart = instRef.current;
      const didMove = moved;
      const mode = dragMode;
      const x1 = Math.min(startX, curX);
      const x2 = Math.max(startX, curX);
      cleanup();
      if (!didMove || !chart || x2 - x1 < 6) return;
      if (mode === 'time') {
        const t1 = pxToTs(chart, x1);
        const t2 = pxToTs(chart, x2);
        if (t1 === null || t2 === null) return;
        let fromMs = Math.min(t1, t2);
        let toMs = Math.max(t1, t2);
        if (toMs - fromMs < 10_000) {
          const mid = (fromMs + toMs) / 2;
          fromMs = mid - 5_000;
          toMs = mid + 5_000;
        }
        timeSelectHandlerRef.current?.(Math.round(fromMs), Math.round(toMs));
      } else {
        const range = pxToCategoryRange(chart, x1, x2);
        if (!range) return;
        catSelectHandlerRef.current?.(range[0], range[1]);
      }
    };

    const onMouseMove = (e: MouseEvent) => {
      updateDragVisual(e.clientX);
    };

    const onMouseUp = () => {
      commitDrag();
    };

    const beginAt = (clientX: number, clientY: number): boolean => {
      if (!instRef.current) return false;
      const chart = instRef.current;
      const bounds = el.getBoundingClientRect();
      const relX = clientX - bounds.left;
      const relY = clientY - bounds.top;
      if (!chart.containPixel({ gridIndex: 0 }, [relX, relY])) return false;

      if (timeSelectHandlerRef.current && pxToTs(chart, relX) !== null) {
        dragMode = 'time';
      } else if (catSelectHandlerRef.current && getCategoryCount(chart) > 0) {
        dragMode = 'category';
      } else {
        return false;
      }

      gridRect = resolveGridRect(chart, bounds.width, bounds.height);
      startX = Math.max(gridRect.x, Math.min(gridRect.x + gridRect.width, relX));
      startY = relY;
      curX = startX;
      active = true;
      moved = false;
      return true;
    };

    const onMouseDown = (e: MouseEvent) => {
      if (e.button !== 0) return;
      if (!beginAt(e.clientX, e.clientY)) return;
      e.preventDefault();
      window.addEventListener('mousemove', onMouseMove);
      window.addEventListener('mouseup', onMouseUp);
      window.addEventListener('keydown', onKeyDown);
    };

    // 触屏仅对分类轴直方图启用智能横滑削峰（纵向滑动立即放行不阻挡页面滚动）
    const onTouchStart = (e: TouchEvent) => {
      if (!catSelectHandlerRef.current || e.touches.length !== 1) return;
      const t = e.touches[0];
      if (!beginAt(t.clientX, t.clientY) || dragMode !== 'category') {
        active = false;
        return;
      }
      touchLocked = 'none';
    };

    const onTouchMove = (e: TouchEvent) => {
      if (!active || dragMode !== 'category' || e.touches.length !== 1) return;
      const t = e.touches[0];
      const bounds = el.getBoundingClientRect();
      const dx = t.clientX - bounds.left - startX;
      const dy = t.clientY - bounds.top - startY;
      if (touchLocked === 'none') {
        if (Math.abs(dx) < 10 && Math.abs(dy) < 10) return;
        if (Math.abs(dx) > Math.abs(dy) * 1.35) {
          touchLocked = 'horizontal';
        } else {
          touchLocked = 'vertical';
          active = false;
          hideOverlay();
          return;
        }
      }
      if (touchLocked === 'horizontal') {
        e.preventDefault();
        updateDragVisual(t.clientX);
      }
    };

    const onTouchEnd = () => {
      if (active && dragMode === 'category' && touchLocked === 'horizontal') {
        commitDrag();
      } else {
        cleanup();
      }
    };

    const onDblClick = (e: MouseEvent) => {
      if (!plotDblClickHandlerRef.current || !instRef.current) return;
      const bounds = el.getBoundingClientRect();
      const relX = e.clientX - bounds.left;
      const relY = e.clientY - bounds.top;
      if (instRef.current.containPixel({ gridIndex: 0 }, [relX, relY])) {
        plotDblClickHandlerRef.current();
      }
    };

    el.addEventListener('mousedown', onMouseDown);
    el.addEventListener('touchstart', onTouchStart, { passive: true });
    el.addEventListener('touchmove', onTouchMove, { passive: false });
    el.addEventListener('touchend', onTouchEnd);
    el.addEventListener('touchcancel', cleanup);
    el.addEventListener('dblclick', onDblClick);
    return () => {
      el.removeEventListener('mousedown', onMouseDown);
      el.removeEventListener('touchstart', onTouchStart);
      el.removeEventListener('touchmove', onTouchMove);
      el.removeEventListener('touchend', onTouchEnd);
      el.removeEventListener('touchcancel', cleanup);
      el.removeEventListener('dblclick', onDblClick);
      cleanup();
    };
  }, [dragEnabled]);

  return (
    <>
      <div
        className={`hm-chart-frame relative w-full group ${dragEnabled && !isCoarse ? 'cursor-crosshair select-none' : ''} ${className}`}
        style={{ height }}
      >
        <div ref={ref} data-hm-chart="" className="w-full h-full" />
        {allowFullscreen && (
          <button
            type="button"
            onClick={() => setFullscreenOpen(true)}
            className={`absolute ${fullscreenButtonClassName || 'top-2 right-2'} z-10 hm-control rounded-lg hover:text-hm-accent focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-hm-focus flex items-center justify-center transition-colors ${
              isCoarse ? 'size-8' : 'size-7'
            }`}
            title="全屏精细查看"
            aria-label="全屏查看图表"
          >
            <Maximize2 className="size-3.5" />
          </button>
        )}
        {dragEnabled && (
          <>
            <div
              ref={overlayRef}
              style={{
                display: 'none',
                backgroundColor: colors.selection,
                borderInline: `1.5px solid ${colors.handle}`,
              }}
              className="pointer-events-none absolute z-20"
            />
            <div
              ref={labelRef}
              style={{
                display: 'none',
                transform: 'translateX(-50%)',
              }}
              className="pointer-events-none absolute z-30 w-max max-w-[min(224px,calc(100%-8px))] px-2 py-1 rounded-md bg-hm-ink border border-hm-gold/60 text-[#FFDC84] text-[11px] leading-4 text-center font-mono tabular-nums [overflow-wrap:anywhere] shadow-sm"
            />
          </>
        )}
      </div>

      {allowFullscreen && (
        <ChartFullscreenModal
          open={fullscreenOpen}
          onClose={() => setFullscreenOpen(false)}
          title={
            <>
              {fullscreenTitle}
              {fullscreenLoading && <span className="text-[11px] font-normal text-[var(--hm-muted)] whitespace-nowrap">加载中...</span>}
            </>
          }
          subtitle={fullscreenSubtitle}
          toolbar={fullscreenToolbar}
          footer={fullscreenFooter}
          mobileActions={fullscreenMobileActions}
          pendingTimeRange={pendingZoomRange}
          onApplyTimeRange={onTimeRangeSelect}
        >
          <div className="flex-1 min-h-0 w-full flex flex-col">
            {fullscreenEmptyText ? (
              <div className="flex-1 flex items-center justify-center text-xs text-[var(--hm-muted)]">
                {fullscreenLoading ? '加载中...' : fullscreenEmptyText}
              </div>
            ) : (
              <EChart
                option={fullscreenOption}
                height="100%"
                merge={merge}
                clearOnKey={clearOnKey}
                onChartClick={onChartClick}
                onChartMouseOver={onChartMouseOver}
                onChartMouseOut={onChartMouseOut}
                onChartGlobalOut={onChartGlobalOut}
                onGeoRoam={onGeoRoam}
                onTimeRangeSelect={onTimeRangeSelect}
                onDataZoomRange={enableTouchFullscreenZoom ? setPendingZoomRange : undefined}
              />
            )}
          </div>
        </ChartFullscreenModal>
      )}
    </>
  );
};

export const EChart = React.memo(EChartInner);
EChart.displayName = 'EChart';
