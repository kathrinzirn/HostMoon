import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ChevronDown, ChevronLeft, ChevronRight, ChevronUp, Clock, Route } from 'lucide-react';
import { isProbeTimeout, latencyColor } from '../api';
import type { ChinaCity } from '../utils/chinaCities';
import { AnimatedLatencyParts } from './ui/AnimatedValue';
import { formatLossPct, hasMeaningfulRouteChange, lossTextClassName, routeBadgeClass } from '../utils/networkColors';
import {
  CHINA_RETURN_ISPS,
  chinaTargetCities,
  type ChinaReturnISP,
  type ChinaRouteWaypointLike,
  formatChinaViaPath,
  normalizeChinaRouteTier,
  routeTierColor,
  summarizeIspEntryGateways,
} from '../utils/chinaEntry';
import {
  effectiveAlertState,
  formatClockTime,
  formatDurationSince,
  healthStateColor,
  healthStateMeta,
  isAlertState,
  isSevereState,
  pickWorstHealthState,
  useNowTick,
  type IspRotationClockState,
  type LinkHealthInfo,
  type LinkHealthState,
  type LinkLiveStats,
} from '../utils/linkHealth';

export type ChinaISPStatMetric = 'p50' | 'p95' | 'max';

export interface ChinaISPMatrixHoverPos {
  family: 'ipv4' | 'ipv6';
  iata?: string;
  isp: ChinaReturnISP;
}

export interface ChinaISPMatrixCell {
  family: 'ipv4' | 'ipv6';
  iata: string;
  isp: ChinaReturnISP;
  active: boolean;
  enabled?: boolean;
  protocol: string;
  port?: number;
  sampleCount: number;
  status?: string;
  p50Ms?: number;
  meanMs: number;
  p95Ms: number;
  maxMs: number;
  lossPct: number;
  /** 脱敏真实途经城市坐标列表（用于展示「经 香港 → 上海」与「◉ 入境口岸」标记） */
  waypoints?: ChinaRouteWaypointLike[];
  /** NextTrace 路由信息（可选） */
  trace?: {
    hasRecord: boolean;
    success: boolean;
    routeLabel?: string;
    routeDetail?: string;
    routeTier?: string;
    hopCount?: number;
    changedFrom?: string;
  };
  /** 可选：后端近 3m 原始实时统计（与用户所选 1h/6h/24h/7d 窗口无关） */
  live?: LinkLiveStats;
  /** 可选：后端 24h 去污染稳健基线 + 实时健康诊断态 */
  health?: LinkHealthInfo;
  onToggleSelect: () => void;
  /** 若提供，则路由徽章可点击触发内嵌路由面板；不提供则为纯只读徽章 */
  onOpenTrace?: () => void;
}

export interface ChinaISPMatrixProps {
  metricStat: ChinaISPStatMetric;
  cells: ChinaISPMatrixCell[];
  /** 当前协议栈（由页面顶部唯一控制栏统一控制） */
  family: 'ipv4' | 'ipv6';
  /** 当前上方 3D 地球正在展示/轮换的运营商（同步高亮对应整行） */
  highlightedIsp?: ChinaReturnISP | null;
  /** 点击左侧运营商行头切换上方地球聚焦该运营商 */
  onSelectIsp?: (isp: ChinaReturnISP) => void;
  /** 单元格或运营商行悬停回调（用于与上方回国路由 3D 地球双向联动） */
  onHoverCell?: (pos: ChinaISPMatrixHoverPos | null) => void;
  /** 观测源是否位于中国内地（国内互测不标“入口”） */
  isDomesticSource?: boolean;
  /** 是否处于运营商自动轮换状态（开启轮换时自动折叠回单行，点击底部按钮展开为完整 4 行矩阵） */
  autoCycle?: boolean;
  /** 可选：页面级同源轮换时钟快照（与顶部 ChinaIspControlStrip 100% 零漂移共享） */
  rotationClock?: IspRotationClockState;
  /** 可选：当前统计窗口短标签（如 "1h" / "6h" / "24h"），用于严重异常卡次级行展示如「6h 126ms」 */
  windowLabel?: string;
  /** 可选：可用运营商数量（未传时按当前 family 有数据的行数自动计算） */
  availableIspCount?: number;
  /** 可选：内嵌于矩阵卡片顶部的态势条插槽（如 <LinkHealthBanner variant="embedded" />） */
  topBanner?: React.ReactNode;
  /** 移动端矩阵卡片底部脚注（如「自动追踪：每 24h」） */
  mobileFooterNote?: React.ReactNode;
  /** 悬浮于全屏 3D 地球底部的通透磨砂玻璃浮岛样式 */
  floating?: boolean;
  /** 展开/收起完整 4 行矩阵时的回调（供外层舞台淡隐左下图例条） */
  onExpandedChange?: (expanded: boolean) => void;
  className?: string;
}

/** 拆出完整精度主延迟与单位（绝不使用省略号截断） */
function formatLatencyParts(ms: number): { num: string; unit: string } | null {
  if (!Number.isFinite(ms) || ms <= 0) return null;
  if (ms >= 1000) return { num: (ms / 1000).toFixed(2), unit: 's' };
  return { num: ms.toFixed(1), unit: 'ms' };
}

/** 紧凑次级延迟文本（完整显示数字与单位，避免截断） */
function fmtCompactMs(ms?: number): string {
  if (ms === undefined || !Number.isFinite(ms) || ms <= 0) return '—';
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)}s`;
  return `${ms.toFixed(1)}ms`;
}

/** 严重异常卡次级行极简延迟（≥100ms 取整节省横向空间，如 126ms） */
function fmtTightMs(ms?: number): string {
  if (ms === undefined || !Number.isFinite(ms) || ms <= 0) return '—';
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)}s`;
  return ms >= 100 ? `${Math.round(ms)}ms` : `${ms.toFixed(1)}ms`;
}

/** 脱敏实时健康诊断 tooltip（严禁出现 IP / hostname / host_id） */
function buildCellHealthTooltip(
  cell: ChinaISPMatrixCell,
  cityLabel: string,
  state: LinkHealthState
): string | undefined {
  const { live, health } = cell;
  if (!live && !health) return undefined;
  const meta = healthStateMeta(state);
  const parts: string[] = [`${cell.isp} · ${cityLabel} (${cell.iata}) · ${meta.label}`];

  if (live && live.samples > 0) {
    const winMin = Math.max(1, Math.round((live.window_sec || 180) / 60));
    const liveSegs: string[] = [];
    if (live.p50_ms > 0) liveSegs.push(`P50 ${fmtCompactMs(live.p50_ms)}`);
    if (live.p95_ms > 0) liveSegs.push(`P95 ${fmtCompactMs(live.p95_ms)}`);
    if (live.jitter_ms > 0) liveSegs.push(`抖动 ±${fmtCompactMs(live.jitter_ms)}`);
    liveSegs.push(`PLR ${formatLossPct(live.loss_pct)}`);
    parts.push(`实时(${winMin}m) ${liveSegs.join(' / ')}`);
  }

  if (health?.baseline_p50_ms && health.baseline_p50_ms > 0) {
    const madStr =
      health.baseline_mad_ms && health.baseline_mad_ms > 0
        ? `±${health.baseline_mad_ms.toFixed(1)}ms`
        : '';
    const ratioStr =
      health.ratio && Number.isFinite(health.ratio) && health.ratio >= 1.05
        ? ` (×${health.ratio.toFixed(2)})`
        : '';
    parts.push(`基线 ${fmtCompactMs(health.baseline_p50_ms)}${madStr}${ratioStr}`);
  }

  if (health?.stretch && Number.isFinite(health.stretch) && health.stretch > 0) {
    parts.push(`RTT ×${health.stretch.toFixed(2)}`);
  }

  if (health?.started_at_ms && isAlertState(state)) {
    parts.push(`始于 ${formatClockTime(health.started_at_ms, Date.now(), true)}`);
  } else if (health?.recovered_at_ms && state === 'recovering') {
    parts.push(`恢复于 ${formatClockTime(health.recovered_at_ms, Date.now(), true)}`);
  }

  return parts.join(' · ');
}

/** 仅在存在异常起始时刻时挂载的 30s 共享动态时长文本（全健康态零定时器订阅） */
const LiveDurationText: React.FC<{
  startedAtMs?: number | null;
  prefix?: string;
  fallback?: string;
}> = ({ startedAtMs, prefix = '', fallback = '' }) => {
  const nowMs = useNowTick(30000);
  const dur = formatDurationSince(startedAtMs, nowMs);
  if (!dur) return fallback ? <>{fallback}</> : null;
  return (
    <>
      {prefix}
      {dur}
    </>
  );
};

/** 实时状态微点：6px 实心 + 2px 同色 22% 光环；仅 critical 启用 2s 柔雾呼吸 */
const HealthStatusDot: React.FC<{
  state: LinkHealthState;
  light: boolean;
  size?: 'sm' | 'md';
  title?: string;
}> = ({ state, light, size = 'md', title }) => {
  const meta = healthStateMeta(state);
  const col = healthStateColor(state, light);
  const px = size === 'sm' ? 'size-[5px]' : 'size-[6px]';
  return (
    <span
      title={title ?? meta.label}
      aria-label={meta.label}
      className={`relative inline-flex items-center justify-center shrink-0 self-center ${px}`}
    >
      {meta.pulseDot && (
        <span
          aria-hidden="true"
          className="hm-health-dot-ring absolute inset-[-2.5px] rounded-full"
          style={{ backgroundColor: col }}
        />
      )}
      <span
        aria-hidden="true"
        className={`relative block rounded-full ${px}`}
        style={{
          backgroundColor: col,
          boxShadow: `0 0 0 2px ${col}38`,
        }}
      />
    </span>
  );
};

/** 迷你入境口岸双同心靶心图标（与 3D 地球 ◉ 图例 100% 一致） */
const GatewayDot: React.FC<{ color: string; size?: 'sm' | 'md'; title?: string }> = ({
  color,
  size = 'md',
  title,
}) => (
  <span
    aria-hidden={!title}
    title={title}
    className={`inline-flex items-center justify-center rounded-full border-[1.5px] bg-white dark:bg-[#0f172a] shrink-0 ${
      size === 'sm' ? 'size-[10px]' : 'size-[11px]'
    }`}
    style={{ borderColor: color }}
  >
    <span
      className={`rounded-full ${size === 'sm' ? 'size-[4.5px]' : 'size-[5px]'}`}
      style={{ backgroundColor: color }}
    />
  </span>
);

/**
 * 中国四网路径矩阵（管理端与游客门户共用），按当前协议栈提供的目标城市分页。
 * - 零重复卡片顶栏：IPv4 / IPv6 与运营商轮换均由页面顶部唯一控制栏统一驱动；
 * - 融合真实途经路径（如「经 香港 → 上海」）与「◉ 入口」入境第一跳标注；
 * - 同源轮换进度条：复用左侧 3px 聚焦竖条（窄屏改为行头底缘 1.5px 横条），与顶部胶囊 100% 零漂移；
 * - 实时故障前景层：`healthy`/`unknown` 零新增噪音；`degraded`/`critical`/`lossy`/`outage` 主数字切实时 3m P50。
 */
export const ChinaISPMatrix: React.FC<ChinaISPMatrixProps> = React.memo(({
  metricStat,
  cells,
  family,
  highlightedIsp = '电信',
  onSelectIsp,
  onHoverCell,
  isDomesticSource = false,
  autoCycle = true,
  rotationClock,
  windowLabel,
  availableIspCount,
  topBanner,
  mobileFooterNote,
  floating = false,
  onExpandedChange,
  className = '',
}) => {
  const [hoveredPos, setHoveredPos] = useState<ChinaISPMatrixHoverPos | null>(null);
  const [expanded, setExpanded] = useState<boolean>(false);
  useEffect(() => {
    onExpandedChange?.(expanded);
  }, [expanded, onExpandedChange]);
  const prevAutoCycleRef = useRef<boolean>(autoCycle);
  useEffect(() => {
    // 从手动暂停重新开启自动轮换时，平滑折叠回单行与地球轮换联动
    if (autoCycle && !prevAutoCycleRef.current) {
      setExpanded(false);
    }
    prevAutoCycleRef.current = autoCycle;
  }, [autoCycle]);
  const cardWrapRef = useRef<HTMLDivElement | null>(null);
  const [cardWidth, setCardWidth] = useState(() =>
    typeof window === 'undefined' ? 1000 : window.innerWidth
  );
  const isWideLayout = cardWidth >= (floating ? 600 : 720);
  useEffect(() => {
    const el = cardWrapRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const sync = () => {
      const w = el.clientWidth;
      if (w > 0) setCardWidth(w);
    };
    sync();
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const [light, setLight] = useState<boolean>(
    () => typeof document !== 'undefined' && document.documentElement.classList.contains('light')
  );

  useEffect(() => {
    const obs = new MutationObserver(() => {
      setLight(document.documentElement.classList.contains('light'));
    });
    obs.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
    return () => obs.disconnect();
  }, []);

  const updateHovered = useCallback(
    (next: ChinaISPMatrixHoverPos | null) => {
      setHoveredPos((prev) => {
        if (
          prev === next ||
          (prev && next && prev.family === next.family && prev.isp === next.isp && prev.iata === next.iata)
        ) {
          return prev;
        }
        return next;
      });
      onHoverCell?.(next);
    },
    [onHoverCell]
  );

  const selectIsp = useCallback(
    (isp: ChinaReturnISP, iata?: string) => {
      updateHovered(iata ? { family, isp, iata } : null);
      onSelectIsp?.(isp);
    },
    [family, onSelectIsp, updateHovered]
  );

  const toggleCellGroup = useCallback((group: ChinaISPMatrixCell[]) => {
    if (group.length === 0) return;
    const allActive = group.every((c) => c.active);
    if (allActive) {
      for (const c of group) {
        if (c.active) c.onToggleSelect();
      }
    } else {
      for (const c of group) {
        if (!c.active) c.onToggleSelect();
      }
    }
  }, []);

  const pickMetric = useCallback(
    (c: ChinaISPMatrixCell) => {
      if (metricStat === 'p95') return c.p95Ms;
      if (metricStat === 'max') return c.maxMs;
      return c.p50Ms && c.p50Ms > 0 ? c.p50Ms : c.meanMs;
    },
    [metricStat]
  );

  const famCells = useMemo(
    () => cells.filter((c) => c.family === family),
    [cells, family]
  );

  // 切换地址族时保留城市列以便对照。地球仅绘制当前地址族的真实终点。
  const cities = useMemo(() => chinaTargetCities(cells), [cells]);
  // 以城市定位，展开趋势面板改变列数时保持刚选中的目标可见。
  const [anchorCity, setAnchorCity] = useState('');
  const pageSize = isWideLayout
    ? Math.max(2, Math.min(6, Math.floor((cardWidth - 160) / 210)))
    : cardWidth < 275 ? 1 : cardWidth < 450 ? 2 : 3;
  const pageIndex = Math.floor(Math.max(0, cities.findIndex(c => c.iata === anchorCity)) / pageSize);
  const pageStart = pageIndex * pageSize;
  const pageCities = useMemo(() => cities.slice(pageStart, pageStart + pageSize), [cities, pageStart, pageSize]);
  const hasPages = cities.length > pageSize;
  const changePage = (index: number) => {
    updateHovered(null);
    setAnchorCity(cities[index]?.iata ?? '');
  };
  const toggleCity = (cell: ChinaISPMatrixCell) => {
    setAnchorCity(cell.iata);
    cell.onToggleSelect();
  };

  // 运营商健康和入境口岸按整行汇总，对比操作只选择本页实际提供的目标。
  const ispRows = useMemo(() => {
    return CHINA_RETURN_ISPS.map((meta) => {
      const rowCells = famCells.filter((c) => c.isp === meta.name);
      const gwSummary = summarizeIspEntryGateways(
        rowCells.map((c) => ({
          iata: c.iata,
          traceSuccess: Boolean(c.trace?.success),
          routeLabel: c.trace?.routeLabel,
          waypoints: c.waypoints,
        })),
        isDomesticSource
      );
      const cellByCity = new Map(rowCells.map(c => [c.iata, c]));
      const pageCells = pageCities.flatMap(city => cellByCity.get(city.iata) ?? []);
      const selectedCount = rowCells.filter((c) => c.active).length;
      const allActive = pageCells.length > 0 && pageCells.every(c => c.active);
      const compareLabel = hasPages
        ? (allActive ? '本页已选' : '本页对比')
        : allActive ? '已全选' : selectedCount ? `已选 ${selectedCount}` : '对比';
      const compareTitle = `${allActive ? '取消勾选' : '勾选'}${meta.name}${hasPages ? '本页' : '全部'} ${pageCells.length} 条趋势曲线`;

      const worstState = pickWorstHealthState(rowCells.map((c) => effectiveAlertState(c.health)));
      const severeCount = rowCells.filter((c) => isSevereState(effectiveAlertState(c.health))).length;
      const alertCount = rowCells.filter((c) => isAlertState(effectiveAlertState(c.health))).length;
      let earliestStartedAtMs: number | null = null;
      for (const c of rowCells) {
        if (!isAlertState(effectiveAlertState(c.health))) continue;
        const ts = c.health?.started_at_ms;
        if (typeof ts === 'number' && Number.isFinite(ts) && ts > 0) {
          if (earliestStartedAtMs === null || ts < earliestStartedAtMs) {
            earliestStartedAtMs = ts;
          }
        }
      }

      return {
        meta,
        rowCells,
        pageCells,
        compareLabel,
        compareTitle,
        cellByCity,
        gwSummary,
        gatewaySet: new Set<string>(gwSummary.gateways),
        selectedCount,
        allActive,
        worstState,
        severeCount,
        alertCount,
        earliestStartedAtMs,
      };
    });
  }, [famCells, hasPages, isDomesticSource, pageCities]);

  const activeIspCount = useMemo(() => {
    if (typeof availableIspCount === 'number' && Number.isFinite(availableIspCount)) {
      return availableIspCount;
    }
    return ispRows.filter((r) => r.rowCells.length > 0).length;
  }, [availableIspCount, ispRows]);

  const canCycle = autoCycle && activeIspCount > 1 && rotationClock !== undefined;
  const clockDurationMs = rotationClock ? Math.max(200, Math.round(rotationClock.durationMs)) : 0;
  const clockElapsedMs = rotationClock
    ? Math.max(0, Math.min(clockDurationMs, Math.round(rotationClock.elapsedMs)))
    : 0;
  const clockPaused = Boolean(rotationClock?.paused);

  // 仅宽屏等高 4 行允许悬停切换聚焦样式；窄栏/分屏左栏（聚焦行双行展开、其余行单行折叠）
  // 严格跟随 highlightedIsp，避免残留 hoveredPos 吞掉折叠行点击或悬停时行高跳动。
  const effectiveFocusedIsp: ChinaReturnISP = isWideLayout
    ? (hoveredPos?.isp ?? highlightedIsp ?? '电信')
    : (highlightedIsp ?? '电信');

  const renderMissingCity = (city: ChinaCity, isp: ChinaReturnISP, compact = false) => (
    <div
      key={city.iata}
      aria-disabled="true"
      title={`${city.name} (${city.iata}) · ${isp}未提供`}
      onMouseEnter={() => updateHovered(null)}
      className={`flex items-center justify-center rounded-[10px] border border-dashed border-[var(--hm-border)] text-[11px] text-[var(--hm-muted)] ${
        compact ? 'gap-2 py-1.5' : 'min-h-[58px] flex-col gap-1 py-2'
      }`}
    >
      <span className="font-mono">{city.iata}{!compact && ` · ${city.name}`}</span>
      <span>未提供</span>
    </div>
  );

  /** 桌面和移动端聚焦行共用城市路径卡片。 */
  const renderCityPathCard = (
    cell: ChinaISPMatrixCell,
    cityLabel: string,
    isGatewayCity: boolean,
    inFocusedRow: boolean,
    mode: 'desktop' | 'mobile'
  ) => {
    const hasSample = cell.sampleCount > 0;
    const unavail = cell.status === 'icmp_unavailable';
    const curVal = pickMetric(cell);
    const bad = hasSample && isProbeTimeout(curVal, cell.lossPct, cell.status);
    const winP50 = cell.p50Ms && cell.p50Ms > 0 ? cell.p50Ms : cell.meanMs;
    const protoTag =
      cell.protocol === 'tcp' && cell.port
        ? `:${cell.port}`
        : String(cell.protocol || '').toUpperCase();
    const tr = cell.trace;
    const hasTrace = Boolean(tr?.success && tr.routeLabel);
    const tier = normalizeChinaRouteTier(tr?.routeTier, tr?.routeLabel, tr?.success);
    const tierCol = routeTierColor(tier, light);
    const hasRouteChange = hasMeaningfulRouteChange(tr?.changedFrom, tr?.routeLabel, tr?.success);

    // 实时健康诊断态（healthy / unknown / suppressed 零新增红色/异常 UI 噪音）
    const suppressed = Boolean(cell.health?.suppressed);
    const healthState: LinkHealthState = unavail
      ? 'unknown'
      : effectiveAlertState(cell.health);
    const isSevere = isSevereState(healthState);
    const isElevated = healthState === 'elevated';
    const isRecovering = healthState === 'recovering';
    const healthMeta = healthStateMeta(healthState);
    const healthColor = healthStateColor(healthState, light);
    const healthTooltip = buildCellHealthTooltip(cell, cityLabel, healthState);

    const liveP50 = cell.live?.p50_ms;
    const liveJitter = cell.live?.jitter_ms;
    const liveLoss = cell.live?.loss_pct;
    const ratio = cell.health?.ratio;
    const deltaMs = cell.health?.delta_ms;
    const baselineP50 = cell.health?.baseline_p50_ms;

    const viaText = formatChinaViaPath(cell.waypoints, hasTrace, mode === 'mobile' ? 4 : 3);
    const fullViaTitle =
      cell.waypoints && cell.waypoints.length > 0
        ? `途经：${cell.waypoints.map((w) => (w.code ? w.code.toUpperCase() : w.label)).join(' → ')} → ${cell.iata}`
        : hasTrace
          ? `${cell.iata} 直达`
          : '暂无逐跳追踪记录';

    const badgeClass = hasTrace
      ? routeBadgeClass(tr!.routeLabel!, tr?.routeTier)
      : 'hm-chip-neutral hover:border-hm-accent/40 hover:text-hm-accent';

    const badgeText = hasTrace
      ? tr!.routeLabel!
      : tr?.hasRecord
        ? '追踪失败'
        : '路由追踪';

    const secondaryMetricText =
      hasSample && !bad && !unavail
        ? metricStat === 'p50'
          ? `P95 ${fmtCompactMs(cell.p95Ms)}`
          : `P50 ${fmtCompactMs(winP50)}`
        : cell.enabled === false
          ? '已停用'
          : '探测中';

    const dp = hasSample && !unavail && !bad ? formatLatencyParts(curVal) : null;
    const liveDp =
      isSevere && healthState !== 'outage'
        ? formatLatencyParts(liveP50 && liveP50 > 0 ? liveP50 : curVal)
        : null;

    const showRatioBadge =
      isSevere &&
      healthState !== 'outage' &&
      typeof ratio === 'number' &&
      Number.isFinite(ratio) &&
      ratio >= 1.25;

    const showElevatedDelta =
      isElevated && typeof deltaMs === 'number' && Number.isFinite(deltaMs) && deltaMs >= 5;
    const showElevatedLoss =
      isElevated &&
      !showElevatedDelta &&
      typeof liveLoss === 'number' &&
      Number.isFinite(liveLoss) &&
      liveLoss >= 2;

    const winPrefix = windowLabel?.trim() || 'P50';
    const effectiveLossForSevere =
      typeof liveLoss === 'number' && Number.isFinite(liveLoss) ? liveLoss : cell.lossPct;

    // 卡片边框与微染：选中蓝框优先级高于状态微边；绝不使用高饱和大红实心底
    const cardToneClass = cell.active
      ? 'border-hm-accent/75 bg-hm-accent/[0.09] ring-2 ring-hm-focus/20 shadow-[inset_0_1px_0_rgba(255,255,255,0.14)]'
      : isSevere || isRecovering
        ? `${healthMeta.cardClass} shadow-[0_1px_2px_rgba(15,23,42,0.03)] hover:border-hm-accent/48`
        : inFocusedRow
          ? 'bg-white/88 dark:bg-white/[0.05] border-[var(--hm-border-strong)]/80 hover:border-hm-accent/48 shadow-[0_1px_2px_rgba(15,23,42,0.03)]'
          : 'hm-card-subtle hover:border-hm-accent/40 hover:bg-[var(--hm-surface-3)]';

    return (
      <div
        role="button"
        tabIndex={0}
        aria-label={`${cityLabel} (${cell.iata}) ${cell.isp}延迟趋势`}
        aria-pressed={cell.active}
        title={healthTooltip}
        onClick={() => toggleCity(cell)}
        onMouseEnter={
          mode === 'desktop' || floating
            ? () => updateHovered({ family: cell.family, iata: cell.iata, isp: cell.isp })
            : undefined
        }
        onKeyDown={(e) => {
          if (e.target !== e.currentTarget) return;
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            toggleCity(cell);
          }
        }}
        className={`@container/cell hm-route-cell relative overflow-hidden min-w-0 w-full text-left ${
          mode === 'mobile'
            ? 'px-1 @[380px]/card:px-2 @[460px]/card:px-2.5 py-1 @[460px]/card:py-1.5 rounded-[10px] gap-1'
            : floating
              ? 'px-2.5 py-1.5 rounded-[10px] gap-1'
              : 'px-3 py-2.5 rounded-[12px] gap-2'
        } border transition-all duration-150 tabular-nums cursor-pointer select-none flex flex-col justify-between ${cardToneClass}`}
      >
        {/* 第 1 行：左（等级圆点/◉入境第一跳图例 + 城市 IATA + 端口） | 右（主延迟 + 次延迟/状态） */}
        <div
          className={`hm-route-reading flex justify-between ${mode === 'mobile' || floating ? 'gap-1' : 'gap-2'} min-w-0 ${
            isSevere ? 'items-start' : 'items-baseline'
          }`}
        >
          <div className={`inline-flex items-center ${mode === 'mobile' ? 'gap-1' : 'gap-1.5'} shrink-0 ${isSevere ? 'pt-[2px]' : ''}`}>
            {isGatewayCity ? (
              <GatewayDot
                color={tierCol}
                size={mode === 'mobile' ? 'sm' : 'md'}
                title={`${cell.iata} 为${cell.isp}入境第一跳`}
              />
            ) : (
              <span
                aria-hidden="true"
                className={`${mode === 'mobile' ? 'size-[6px]' : 'size-[7px]'} rounded-full shrink-0`}
                style={{ backgroundColor: tierCol }}
              />
            )}
            <span
              title={
                isGatewayCity
                  ? `${cityLabel} (${cell.iata}) · ${cell.isp}入境第一跳`
                  : `${cityLabel} (${cell.iata})`
              }
              className={`${mode === 'mobile' ? 'text-[11.5px] @[460px]/card:text-[12px]' : 'text-[12.5px]'} font-mono font-semibold text-[var(--hm-text)] whitespace-nowrap`}
            >
              {cell.iata}
            </span>
            <span className="text-[10px] text-[var(--hm-text-secondary)] whitespace-nowrap">{cityLabel}</span>
            <span className="hidden @[285px]/cell:inline text-[9.5px] font-mono text-[var(--hm-muted)] opacity-60 whitespace-nowrap shrink-0">
              {protoTag}
            </span>
          </div>

          {isSevere ? (
            /* 严重异常前景层（degraded / critical / lossy / outage）：主数字切实时 3m P50，窗口 P50 降为次级等宽小字 */
            <div className="flex flex-col items-end gap-0.5 shrink-0 whitespace-nowrap tabular-nums">
              <div className="inline-flex items-center gap-1.5">
                <span
                  className="inline-flex items-baseline gap-0.5 text-[14.5px] font-bold tracking-tight leading-none"
                  style={{ color: healthColor }}
                >
                  {healthState === 'outage' ? (
                    <span className="text-[12.5px]">中断</span>
                  ) : liveDp ? (
                    <AnimatedLatencyParts ms={liveP50 && liveP50 > 0 ? liveP50 : curVal} />
                  ) : (
                    <span className="text-[12px]">超时</span>
                  )}
                </span>
                {showRatioBadge && (
                  <span
                    data-num-anim="metric"
                    className={`inline-flex items-center px-1 py-px rounded-[5px] text-[9.5px] font-mono font-semibold leading-[13px] ${healthMeta.badgeClass}`}
                  >
                    ×{ratio!.toFixed(1)}
                  </span>
                )}
                {healthState === 'lossy' &&
                  !showRatioBadge &&
                  typeof effectiveLossForSevere === 'number' &&
                  Number.isFinite(effectiveLossForSevere) && (
                    <span
                      data-num-anim="metric"
                      className={`inline-flex items-center px-1 py-px rounded-[5px] text-[9.5px] font-mono font-semibold leading-[13px] ${healthMeta.badgeClass}`}
                    >
                      PLR {formatLossPct(effectiveLossForSevere)}
                    </span>
                  )}
                <HealthStatusDot
                  state={healthState}
                  light={light}
                  size="md"
                  title={`${healthMeta.label}${healthTooltip ? ` · ${healthTooltip}` : ''}`}
                />
              </div>
              <div data-num-anim="metric" className="inline-flex items-baseline gap-1 text-[9.5px] font-mono leading-none text-[var(--hm-muted)]">
                {hasSample && !bad && winP50 > 0 ? (
                  <span>
                    {winPrefix} {fmtTightMs(winP50)}
                  </span>
                ) : baselineP50 && baselineP50 > 0 ? (
                  <span>基线 {fmtTightMs(baselineP50)}</span>
                ) : null}
                {healthState !== 'outage' &&
                  typeof effectiveLossForSevere === 'number' &&
                  Number.isFinite(effectiveLossForSevere) && (
                    <>
                      {(hasSample && !bad && winP50 > 0) || (baselineP50 && baselineP50 > 0) ? (
                        <span className="opacity-45">·</span>
                      ) : null}
                      <span
                        className={
                          effectiveLossForSevere >= 2
                            ? `${healthMeta.textClass} font-semibold`
                            : 'opacity-80'
                        }
                      >
                        PLR {formatLossPct(effectiveLossForSevere)}
                      </span>
                    </>
                  )}
              </div>
            </div>
          ) : (
            /* healthy / unknown（零改动） + elevated / recovering（保持窗口主数字 + 轻量微标） */
            <div
              data-num-anim="metric"
              className={`inline-flex items-baseline ${
                mode === 'mobile' || floating ? 'gap-1' : 'gap-1.5 sm:gap-2'
              } shrink-0 whitespace-nowrap tabular-nums`}
            >
              <span
                className={`inline-flex items-baseline gap-0.5 ${
                  mode === 'mobile'
                    ? 'text-[12px] @[460px]/card:text-[13px]'
                    : floating
                      ? 'text-[13px]'
                      : 'text-[14.5px]'
                } font-bold tracking-tight leading-none`}
                style={{
                  color: !hasSample
                    ? 'var(--hm-muted)'
                    : latencyColor(curVal, cell.lossPct, cell.status, suppressed),
                }}
              >
                {!hasSample ? (
                  <span className="text-[12px]">{cell.enabled === false ? '已停用' : '暂无样本'}</span>
                ) : unavail ? (
                  <span className="text-[12px]">不可用</span>
                ) : bad ? (
                  <span className="text-[12px]">超时</span>
                ) : dp ? (
                  <AnimatedLatencyParts ms={curVal} />
                ) : (
                  '—'
                )}
              </span>

              {showElevatedDelta && (
                <span
                  title={healthTooltip}
                  className="text-[10px] font-mono font-semibold text-hm-warn"
                >
                  +{Math.round(deltaMs!)}ms
                </span>
              )}
              {showElevatedLoss && (
                <span
                  title={healthTooltip}
                  className="text-[10px] font-mono font-semibold text-hm-warn"
                >
                  {formatLossPct(liveLoss)}
                </span>
              )}
              {isRecovering && (
                <span
                  className={`inline-flex items-center px-1.5 py-px rounded-full text-[9.5px] font-medium leading-[13px] ${healthMeta.badgeClass}`}
                >
                  恢复中
                </span>
              )}

              {hasSample && !showElevatedDelta && !showElevatedLoss && !isRecovering && (
                <span
                  className="hidden @[270px]/cell:inline text-[10px] font-mono text-[var(--hm-muted)] opacity-80"
                >
                  {secondaryMetricText}
                </span>
              )}
              {hasSample && !isRecovering && !showElevatedLoss && !showElevatedDelta && (
                <span
                  className={`${
                    mode === 'mobile' ? 'hidden @[470px]/card:inline' : ''
                  } text-[10px] font-mono ${
                    hasSample && !unavail
                      ? lossTextClassName(cell.lossPct, suppressed)
                      : 'text-[var(--hm-muted)]'
                  }`}
                >
                  {hasSample && !unavail ? formatLossPct(cell.lossPct) : '—'}
                </span>
              )}
              {(isElevated || isRecovering) && (
                <HealthStatusDot state={healthState} light={light} size="sm" />
              )}
            </div>
          )}
        </div>

        {/* 第 2 行：左（线路徽章 + 跳数） | 右（正常态=真实途经路径；严重异常=紧凑持续时长与抖动/PLR 摘要） */}
        <div
          className={`${
            floating || mode === 'mobile' ? 'pt-1' : 'pt-1.5'
          } hm-matrix-route-path border-t border-[var(--hm-border)]/80 flex items-center justify-between gap-1.5 min-w-0`}
        >
          <div className="inline-flex items-center gap-1.5 min-w-0 shrink-0 max-w-[56%]">
            {cell.onOpenTrace ? (
              <button
                type="button"
                onClick={(ev) => {
                  ev.stopPropagation();
                  setAnchorCity(cell.iata);
                  cell.onOpenTrace?.();
                }}
                aria-label={`查看${cityLabel}${cell.isp}逐跳路由`}
                title={
                  hasTrace
                    ? `查看逐跳路由 · ${tr?.routeDetail || tr?.routeLabel}${tr?.hopCount ? ` · ${tr.hopCount}跳` : ''}`
                    : '查看逐跳路由'
                }
                className={`inline-flex items-center gap-1 min-w-0 max-w-full px-1.5 py-[1.5px] rounded-[6px] text-[10px] leading-[15px] tracking-tight font-semibold border transition whitespace-nowrap hover:brightness-110 active:scale-[0.98] cursor-pointer ${badgeClass}`}
              >
                <Route className="hidden @[940px]/card:inline w-2.5 h-2.5 shrink-0 opacity-75" />
                <span className="truncate">{badgeText}</span>
                {hasRouteChange && (
                  <span
                    className="w-1.5 h-1.5 rounded-full bg-hm-caution shrink-0"
                    title={`路由变动：${tr?.changedFrom} → ${tr?.routeLabel}`}
                  />
                )}
              </button>
            ) : (
              <span
                title={
                  hasTrace
                    ? `${tr?.routeDetail || tr?.routeLabel}${tr?.hopCount ? ` · ${tr.hopCount}跳` : ''}`
                    : undefined
                }
                className={`inline-flex items-center gap-1 min-w-0 max-w-full px-1.5 py-[1.5px] rounded-[6px] text-[10px] leading-[15px] tracking-tight font-semibold border whitespace-nowrap ${badgeClass}`}
              >
                <span className="truncate">{badgeText}</span>
              </span>
            )}
            {hasTrace && (tr?.hopCount || 0) > 0 && !isSevere && (
              <span className="hidden @[900px]/card:inline text-[9.5px] font-mono text-[var(--hm-muted)] opacity-65 whitespace-nowrap shrink-0">
                {tr!.hopCount}跳
              </span>
            )}
          </div>

          {isSevere ? (
            <span
              title={`${healthTooltip ?? healthMeta.label} · ${fullViaTitle}`}
              className={`inline-flex items-center justify-end gap-1 text-[10px] font-mono truncate text-right min-w-0 ${healthMeta.textClass}`}
            >
              <Clock className="size-2.5 shrink-0 opacity-80" aria-hidden="true" />
              <span className="truncate">
                {cell.health?.started_at_ms ? (
                  <LiveDurationText
                    startedAtMs={cell.health.started_at_ms}
                    prefix="持续 "
                    fallback={healthMeta.label}
                  />
                ) : (
                  healthMeta.label
                )}
                {healthState === 'outage'
                  ? ' · 连续超时'
                  : healthState === 'lossy' &&
                      typeof effectiveLossForSevere === 'number' &&
                      Number.isFinite(effectiveLossForSevere)
                    ? ` · PLR ${formatLossPct(effectiveLossForSevere)}`
                    : typeof liveJitter === 'number' && Number.isFinite(liveJitter) && liveJitter >= 10
                      ? ` · 抖动 ±${Math.round(liveJitter)}ms`
                      : typeof effectiveLossForSevere === 'number' &&
                          Number.isFinite(effectiveLossForSevere) &&
                          effectiveLossForSevere >= 2
                        ? ` · PLR ${formatLossPct(effectiveLossForSevere)}`
                        : ''}
              </span>
            </span>
          ) : isRecovering && baselineP50 && baselineP50 > 0 ? (
            <span
              title={`${healthTooltip ?? '恢复中'} · ${fullViaTitle}`}
              className="text-[10px] font-mono text-hm-ok truncate text-right min-w-0"
            >
              基线 {fmtTightMs(baselineP50)}
            </span>
          ) : mode === 'mobile' && hasSample && !unavail && cell.lossPct > 0 ? (
            <>
              <span
                title={fullViaTitle}
                className={`@[470px]/card:hidden text-[9.5px] font-mono truncate text-right min-w-0 ${lossTextClassName(cell.lossPct, suppressed)}`}
              >
                {formatLossPct(cell.lossPct)}
              </span>
              <span
                title={fullViaTitle}
                className="hidden @[470px]/card:inline text-[10.5px] font-mono text-[var(--hm-muted)] truncate text-right min-w-0"
              >
                {viaText}
              </span>
            </>
          ) : (
            <span
              title={fullViaTitle}
              className="text-[10.5px] font-mono text-[var(--hm-muted)] truncate text-right min-w-0"
            >
              {viaText}
            </span>
          )}
        </div>
      </div>
    );
  };

  const hiddenRows = expanded
    ? []
    : ispRows.filter((r) => r.meta.name !== effectiveFocusedIsp);
  const hiddenSelected = hiddenRows.reduce((acc, r) => acc + r.selectedCount, 0);
  const hiddenSevere = hiddenRows.reduce((acc, r) => acc + r.severeCount, 0);
  const hiddenWorst = hiddenSevere > 0
    ? pickWorstHealthState(hiddenRows.map((r) => r.worstState))
    : 'unknown';
  const hiddenMeta = hiddenSevere > 0 ? healthStateMeta(hiddenWorst) : null;

  const clockTargetIsp: ChinaReturnISP = highlightedIsp ?? '电信';
  const headerWidth = cardWidth >= 960 ? 164 : cardWidth >= 740 ? 148 : 124;
  const cityColumns = `repeat(${pageCities.length}, minmax(0, 1fr))`;

  return (
    <div className={`@container flex flex-col min-w-0 ${className}`}>
      <div
        ref={cardWrapRef}
        style={floating ? { maxHeight: 'min(50dvh, var(--hm-matrix-max-height, 50dvh))' } : undefined}
        onMouseLeave={() => {
          if (hoveredPos) updateHovered(null);
        }}
        className={
          floating
            ? '@container/card rounded-[14px] hm-globe-strip overflow-y-auto overscroll-contain min-w-0'
            : '@container/card hm-card overflow-hidden min-w-0'
        }
      >
        {topBanner}

        {/* 桌面/宽容器（floating ≥600px / 常规 ≥720px）：去表头；默认/轮换态折叠为当前聚焦运营商单行，点击展开为完整 4 行矩阵 */}
        {!cities.length ? (
          <p className="px-4 py-5 text-center text-xs text-[var(--hm-muted)]">
            当前协议暂无可用城市，请切换协议或观测源
          </p>
        ) : isWideLayout ? (
          <div className={`flex flex-col ${floating ? 'p-1.5 gap-1' : 'p-2.5 gap-1.5'}`}>
            {(expanded
              ? ispRows
              : ispRows.filter((r) => r.meta.name === effectiveFocusedIsp).slice(0, 1)
            ).map(
              ({
                meta,
                rowCells,
                pageCells,
                compareLabel,
                compareTitle,
                cellByCity,
                gwSummary,
                gatewaySet,
                selectedCount,
                allActive,
                worstState,
                severeCount,
                earliestStartedAtMs,
              }) => {
                const isFocusedRow = effectiveFocusedIsp === meta.name;
                // 轮换进度条仅绑定当前轮换中的聚焦行，避免展开态悬停其他行时进度条错位
                const showRowProgress = canCycle && meta.name === clockTargetIsp && isFocusedRow;
                const rowHasAlert = isAlertState(worstState);
                const rowIsRecovering = worstState === 'recovering';
                const rowHealthMeta = healthStateMeta(worstState);

                const gwText = !rowCells.length ? '未提供'
                  : gwSummary.gateways.length ? gwSummary.gateways.join(' · ')
                  : isDomesticSource ? '境内互测'
                  : rowCells.some(c => c.trace?.success) ? '入口未知' : '待追踪';
                const repTier = rowCells.reduce<ReturnType<typeof normalizeChinaRouteTier>>(
                  (best, c) => {
                    const t = normalizeChinaRouteTier(
                      c.trace?.routeTier,
                      c.trace?.routeLabel,
                      c.trace?.success
                    );
                    const rank = (x: string) =>
                      x === 'premium' ? 3 : x === 'direct' ? 2 : x === 'transit' ? 1 : 0;
                    return rank(t) > rank(best) ? t : best;
                  },
                  'unknown'
                );
                const repCol = routeTierColor(repTier, light);

                return (
                  <div
                    key={meta.name}
                    onMouseEnter={() => {
                      if (rowCells.length && hoveredPos?.isp !== meta.name) {
                        updateHovered({ family, isp: meta.name });
                      }
                    }}
                    style={{ gridTemplateColumns: `${headerWidth}px ${cityColumns}` }}
                    className={`relative grid ${
                      floating ? 'gap-1.5 p-1 rounded-[12px]' : 'gap-2 p-1.5 rounded-[14px]'
                    } items-stretch border transition-all duration-200 ${
                      isFocusedRow
                        ? 'bg-hm-accent/[0.05] border-hm-accent/26'
                        : 'border-transparent hover:bg-[var(--hm-surface-2)]/50'
                    }`}
                  >
                    {/* 左侧 3px 聚焦竖条：自动轮换时复用为同源 scaleY 进度轨道，手动/非轮换保持静态实心 */}
                    {isFocusedRow && (
                      <span
                        aria-hidden="true"
                        className={`pointer-events-none absolute left-0 top-3 bottom-3 w-[3px] rounded-r-full overflow-hidden transition-colors duration-200 ${
                          showRowProgress
                            ? 'bg-hm-accent/18'
                            : 'bg-hm-accent'
                        }`}
                      >
                        {showRowProgress && rotationClock && (
                          <span
                            key={`${meta.name}-${rotationClock.cycleKey}-${clockDurationMs}-${clockElapsedMs}`}
                            className="hm-isp-progress-y block w-full h-full rounded-r-full bg-hm-accent transition-opacity duration-150"
                            style={{
                              animationDuration: `${clockDurationMs}ms`,
                              animationDelay: `-${clockElapsedMs}ms`,
                              animationPlayState: clockPaused ? 'paused' : 'running',
                              opacity: clockPaused ? 0.55 : 1,
                            }}
                          />
                        )}
                      </span>
                    )}

                    {/* 运营商行头聚焦地球，右侧按钮切换本页可用目标。 */}
                    <div
                      role="button"
                      aria-disabled={!rowCells.length}
                      tabIndex={rowCells.length ? 0 : -1}
                      onClick={rowCells.length ? () => selectIsp(meta.name) : undefined}
                      onKeyDown={(e) => {
                        if (rowCells.length && e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                          e.preventDefault();
                          selectIsp(meta.name);
                        }
                      }}
                      title={!rowCells.length ? undefined :
                        rowHasAlert || rowIsRecovering
                          ? `切换上方地球聚焦「${meta.name} (${meta.asn})」回国路由 · 当前：${rowHealthMeta.label}`
                          : `切换上方地球聚焦「${meta.name} (${meta.asn})」回国路由`
                      }
                      className={`flex flex-col justify-between ${
                        floating ? 'px-2 py-1 rounded-[9px]' : 'px-2.5 py-2 rounded-[11px]'
                      } transition-colors ${rowCells.length ? 'cursor-pointer' : 'opacity-60'} select-none min-w-0 ${
                        isFocusedRow
                          ? 'text-hm-accent'
                          : 'text-[var(--hm-text)] hover:bg-black/[0.025] dark:hover:bg-white/[0.04]'
                      }`}
                    >
                      <div className="flex items-baseline justify-between gap-1.5 min-w-0">
                        <span className="inline-flex items-center gap-1.5 min-w-0">
                          {rowHasAlert || rowIsRecovering ? (
                            <HealthStatusDot
                              state={worstState}
                              light={light}
                              size="sm"
                              title={`${meta.name}：${rowHealthMeta.label}`}
                            />
                          ) : (
                            <span
                              aria-hidden="true"
                              className={`size-1.5 rounded-full shrink-0 transition-opacity ${
                                isFocusedRow
                                  ? 'bg-hm-accent opacity-100'
                                  : 'opacity-45'
                              }`}
                              style={isFocusedRow ? undefined : { backgroundColor: repCol }}
                            />
                          )}
                          <span className="text-[12.5px] font-semibold tracking-tight whitespace-nowrap">
                            {meta.name}
                          </span>
                        </span>
                        <span className="font-mono text-[9.5px] text-[var(--hm-muted)] opacity-70 whitespace-nowrap shrink-0">
                          {meta.asn}
                        </span>
                      </div>

                      <div className="mt-2 flex items-center justify-between gap-1.5 min-w-0">
                        {severeCount > 0 ? (
                          <span
                            title={`入境口岸：${gwText}`}
                            className={`inline-flex items-center gap-1 text-[10px] font-mono font-medium truncate min-w-0 ${rowHealthMeta.textClass}`}
                          >
                            <span className="truncate">
                              {severeCount}/{rowCells.length} 异常
                              {earliestStartedAtMs ? (
                                <>
                                  {' · '}
                                  <LiveDurationText startedAtMs={earliestStartedAtMs} />
                                </>
                              ) : null}
                            </span>
                          </span>
                        ) : rowIsRecovering ? (
                          <span
                            title={`入境口岸：${gwText}`}
                            className="inline-flex items-center gap-1 text-[10px] font-mono text-hm-ok truncate min-w-0"
                          >
                            <span className="truncate">恢复中</span>
                          </span>
                        ) : (
                          <span className="inline-flex items-center gap-1 text-[10px] font-mono text-[var(--hm-muted)] truncate min-w-0">
                            {gwSummary.gateways.length > 0 && <GatewayDot color={repCol} size="sm" />}
                            <span className="truncate">{gwText}</span>
                          </span>
                        )}
                        {pageCells.length > 0 && (
                          <button
                            type="button"
                            onClick={(ev) => {
                              ev.stopPropagation();
                              toggleCellGroup(pageCells);
                            }}
                            aria-pressed={allActive}
                            title={compareTitle}
                            className={`px-1.5 py-[1px] rounded-full text-[9.5px] font-medium border transition-colors whitespace-nowrap shrink-0 tabular-nums cursor-pointer ${
                              allActive || selectedCount > 0
                                ? 'bg-hm-accent/14 border-hm-accent/35 text-hm-accent'
                                : 'border-[var(--hm-border)] text-[var(--hm-muted)] hover:border-hm-accent/38 hover:text-hm-accent'
                            }`}
                          >
                            {compareLabel}
                          </button>
                        )}
                      </div>
                    </div>

                    {/* 仅当前页参与排版，缺失组合没有可点击元素。 */}
                    {pageCities.map((city) => {
                      const cell = cellByCity.get(city.iata);
                      if (!cell) return renderMissingCity(city, meta.name);
                      return (
                        <React.Fragment key={city.iata}>
                          {renderCityPathCard(
                            cell,
                            city.name,
                            gatewaySet.has(city.iata),
                            isFocusedRow,
                            'desktop'
                          )}
                        </React.Fragment>
                      );
                    })}
                  </div>
                );
              }
            )}
          </div>
        ) : (
          /* 窄屏 / 移动端 / 分屏窄左栏：默认折叠仅显示当前聚焦运营商，点击展开其余 3 家 */
          <div className={`flex flex-col ${floating ? 'p-1.5 gap-1' : 'p-2.5 gap-2'}`}>
            {(expanded
              ? ispRows
              : ispRows.filter((r) => r.meta.name === effectiveFocusedIsp).slice(0, 1)
            ).map(
              ({
                meta,
                rowCells,
                pageCells,
                compareLabel,
                compareTitle,
                cellByCity,
                gwSummary,
                gatewaySet,
                selectedCount,
                allActive,
                worstState,
                severeCount,
                earliestStartedAtMs,
              }) => {
                const isFocusedRow = effectiveFocusedIsp === meta.name;
                const showMobileProgress = canCycle && meta.name === clockTargetIsp && isFocusedRow;
                const rowHasAlert = isAlertState(worstState);
                const rowIsRecovering = worstState === 'recovering';
                const rowHealthMeta = healthStateMeta(worstState);
                const repTier = rowCells.reduce<ReturnType<typeof normalizeChinaRouteTier>>(
                  (best, c) => {
                    const t = normalizeChinaRouteTier(
                      c.trace?.routeTier,
                      c.trace?.routeLabel,
                      c.trace?.success
                    );
                    const rank = (x: string) =>
                      x === 'premium' ? 3 : x === 'direct' ? 2 : x === 'transit' ? 1 : 0;
                    return rank(t) > rank(best) ? t : best;
                  },
                  'unknown'
                );
                const repCol = routeTierColor(repTier, light);

                return (
                  <div
                    key={meta.name}
                    onMouseEnter={
                      floating
                        ? () => {
                            if (rowCells.length && hoveredPos?.isp !== meta.name) {
                              updateHovered({ family, isp: meta.name });
                            }
                          }
                        : undefined
                    }
                    className={`rounded-[14px] border p-2 transition-colors ${
                      isFocusedRow
                        ? 'bg-hm-accent/[0.05] border-hm-accent/30 space-y-1.5'
                        : 'border-[var(--hm-border)] bg-[var(--hm-surface-2)]/35 space-y-1.5'
                    }`}
                  >
                    <div
                      role="button"
                      aria-disabled={!rowCells.length}
                      tabIndex={rowCells.length ? 0 : -1}
                      onClick={rowCells.length ? () => selectIsp(meta.name) : undefined}
                      onKeyDown={(e) => {
                        if (rowCells.length && e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                          e.preventDefault();
                          selectIsp(meta.name);
                        }
                      }}
                      className={`relative flex items-center justify-between gap-2 px-1 ${rowCells.length ? 'cursor-pointer' : 'opacity-60'} select-none ${
                        showMobileProgress ? 'pb-1.5' : ''
                      }`}
                    >
                      <div className="inline-flex items-center gap-1.5 min-w-0">
                        {rowHasAlert || rowIsRecovering ? (
                          <HealthStatusDot
                            state={worstState}
                            light={light}
                            size="sm"
                            title={`${meta.name}：${rowHealthMeta.label}`}
                          />
                        ) : (
                          <span
                            className={`size-1.5 rounded-full shrink-0 ${
                              isFocusedRow ? 'bg-hm-accent' : ''
                            }`}
                            style={isFocusedRow ? undefined : { backgroundColor: repCol }}
                          />
                        )}
                        <span
                          className={`text-[12px] font-semibold whitespace-nowrap ${
                            isFocusedRow
                              ? 'text-hm-accent'
                              : 'text-[var(--hm-text)]'
                          }`}
                        >
                          {meta.name}
                        </span>
                        <span className="text-[9.5px] font-mono text-[var(--hm-muted)] opacity-70 whitespace-nowrap">
                          {meta.asn}
                        </span>
                        {severeCount > 0 ? (
                          <span
                            className={`inline-flex items-center gap-1 text-[9.5px] font-mono font-medium truncate ${rowHealthMeta.textClass}`}
                          >
                            <span className="opacity-35">·</span>
                            <span>
                              {severeCount}/{rowCells.length} 异常
                              {earliestStartedAtMs ? (
                                <>
                                  {' '}
                                  <LiveDurationText startedAtMs={earliestStartedAtMs} />
                                </>
                              ) : null}
                            </span>
                          </span>
                        ) : rowIsRecovering ? (
                          <span className="inline-flex items-center gap-1 text-[9.5px] font-mono text-hm-ok whitespace-nowrap">
                            <span className="opacity-35">·</span>
                            <span>恢复中</span>
                          </span>
                        ) : gwSummary.gateways.length > 0 ? (
                          <span className="inline-flex items-center gap-1 text-[9.5px] font-mono text-[var(--hm-muted)] whitespace-nowrap">
                            <span className="opacity-35">·</span>
                            <GatewayDot color={repCol} size="sm" />
                            <span>{gwSummary.gateways.join('·')}</span>
                          </span>
                        ) : null}
                      </div>

                      {pageCells.length > 0 && (
                        <button
                          type="button"
                          aria-pressed={allActive}
                          title={compareTitle}
                          onClick={(ev) => {
                            ev.stopPropagation();
                            toggleCellGroup(pageCells);
                          }}
                          className={`px-2 py-0.5 rounded-full text-[10px] font-medium border whitespace-nowrap shrink-0 tabular-nums cursor-pointer transition-colors ${
                            allActive || selectedCount > 0
                              ? 'bg-hm-accent/14 border-hm-accent/35 text-hm-accent'
                              : 'border-[var(--hm-border)] text-[var(--hm-muted)] hover:border-hm-accent/38 hover:text-hm-accent'
                          }`}
                        >
                          {compareLabel}
                        </button>
                      )}

                      {/* 窄屏行头底缘 1.5px 同源横向进度条 */}
                      {showMobileProgress && rotationClock && (
                        <span
                          aria-hidden="true"
                          className="pointer-events-none absolute bottom-0 left-2 right-2 h-[1.5px] rounded-full overflow-hidden bg-hm-accent/18"
                        >
                          <span
                            key={`m-${meta.name}-${rotationClock.cycleKey}-${clockDurationMs}-${clockElapsedMs}`}
                            className="hm-isp-progress-x block w-full h-full rounded-full bg-hm-accent transition-opacity duration-150"
                            style={{
                              animationDuration: `${clockDurationMs}ms`,
                              animationDelay: `-${clockElapsedMs}ms`,
                              animationPlayState: clockPaused ? 'paused' : 'running',
                              opacity: clockPaused ? 0.55 : 1,
                            }}
                          />
                        </span>
                      )}
                    </div>

                    {isFocusedRow ? (
                      <div className="grid gap-1.5" style={{ gridTemplateColumns: cityColumns }}>
                        {pageCities.map((city) => {
                          const cell = cellByCity.get(city.iata);
                          if (!cell) return renderMissingCity(city, meta.name);
                          return (
                            <React.Fragment key={city.iata}>
                              {renderCityPathCard(
                                cell,
                                city.name,
                                gatewaySet.has(city.iata),
                                true,
                                'mobile'
                              )}
                            </React.Fragment>
                          );
                        })}
                      </div>
                    ) : (
                      <div className="grid gap-1.5" style={{ gridTemplateColumns: cityColumns }}>
                        {pageCities.map((city) => {
                          const cell = cellByCity.get(city.iata);
                          if (!cell) return renderMissingCity(city, meta.name, true);
                          const hasSample = cell.sampleCount > 0;
                          const unavail = cell.status === 'icmp_unavailable';
                          const curVal = pickMetric(cell);
                          const bad = hasSample && isProbeTimeout(curVal, cell.lossPct, cell.status);
                          const suppressed = Boolean(cell.health?.suppressed);
                          const st = unavail ? 'unknown' : effectiveAlertState(cell.health);
                          const severe = isSevereState(st);
                          const shownVal =
                            severe && st !== 'outage' && cell.live?.p50_ms && cell.live.p50_ms > 0
                              ? cell.live.p50_ms
                              : curVal;
                          const dp =
                            hasSample && !unavail && (!bad || severe) && st !== 'outage'
                              ? formatLatencyParts(shownVal)
                              : null;
                          const stColor = healthStateColor(st, light);
                          const t = normalizeChinaRouteTier(
                            cell.trace?.routeTier,
                            cell.trace?.routeLabel,
                            cell.trace?.success
                          );
                          const tc = routeTierColor(t, light);
                          const isGw = gatewaySet.has(city.iata);
                          return (
                            <button
                              key={city.iata}
                              type="button"
                              aria-pressed={cell.active}
                              title={
                                cell.active
                                  ? `取消勾选${city.name}${meta.name}延迟趋势`
                                  : `查看${city.name}${meta.name}延迟趋势`
                              }
                              onMouseEnter={
                                floating
                                  ? () => updateHovered({ family: cell.family, iata: cell.iata, isp: cell.isp })
                                  : undefined
                              }
                              onClick={() => {
                                selectIsp(meta.name, floating ? cell.iata : undefined);
                                toggleCity(cell);
                              }}
                              className={`relative overflow-hidden px-2 py-1.5 rounded-[10px] border text-left transition-colors tabular-nums min-w-0 cursor-pointer select-none active:scale-[0.98] ${
                                cell.active
                                  ? 'border-hm-accent/65 bg-hm-accent/[0.08] ring-1 ring-hm-focus/20 hover:border-hm-accent/85'
                                  : 'hm-card-subtle hover:border-hm-accent/48 hover:bg-white/75 dark:hover:bg-white/[0.06]'
                              }`}
                            >
                              <div className="flex items-center justify-between gap-1 text-[10.5px]">
                                <span className="inline-flex items-center gap-1 text-[var(--hm-text-secondary)] font-medium whitespace-nowrap">
                                  {isGw ? (
                                    <GatewayDot color={tc} size="sm" />
                                  ) : (
                                    <span
                                      className="size-[5.5px] rounded-full shrink-0"
                                      style={{ backgroundColor: tc }}
                                    />
                                  )}
                                  <span className="font-mono">{city.iata}</span>
                                </span>
                                <span
                                  data-num-anim="metric"
                                  className="font-mono font-bold text-[11.5px] whitespace-nowrap"
                                  style={{
                                    color: !hasSample
                                      ? 'var(--hm-muted)'
                                      : severe
                                        ? stColor
                                        : latencyColor(curVal, cell.lossPct, cell.status, suppressed),
                                  }}
                                >
                                  {!hasSample
                                    ? cell.enabled === false ? '已停用' : '暂无样本'
                                    : unavail
                                      ? '不可用'
                                      : st === 'outage'
                                        ? '中断'
                                        : bad && !severe
                                          ? '超时'
                                          : dp
                                            ? `${dp.num}${dp.unit}`
                                            : '—'}
                                </span>
                              </div>
                              {severe && (
                                <span
                                  aria-hidden="true"
                                  className="pointer-events-none absolute bottom-0 inset-x-0 h-[2px]"
                                  style={{ backgroundColor: stColor, opacity: 0.78 }}
                                />
                              )}
                            </button>
                          );
                        })}
                      </div>
                    )}
                  </div>
                );
              }
            )}
          </div>
        )}

        {/* 同一分页控制四行，窄屏或展开后也始终可以切换城市。 */}
        {cities.length > 0 && (
          <div
            onMouseEnter={() => updateHovered(null)}
            className={`flex flex-wrap items-center justify-center border-t border-[var(--hm-border)] text-[11px] font-medium text-[var(--hm-muted)] ${
              floating ? 'sticky bottom-0 z-10 bg-[var(--hm-surface-2)]' : 'bg-[var(--hm-surface-2)]/30'
            }`}
          >
            {hasPages && (
              <nav aria-label="矩阵城市" className="inline-flex items-center gap-0.5 px-1">
                <button
                  type="button"
                  aria-label="上一页城市"
                  disabled={pageStart === 0}
                  onClick={() => changePage(pageStart - pageSize)}
                  className="grid size-8 place-items-center rounded-lg enabled:cursor-pointer enabled:hover:text-hm-accent disabled:opacity-35"
                >
                  <ChevronLeft className="size-4" />
                </button>
                <label className="relative flex items-center gap-1 px-1 h-8 rounded-lg hover:text-hm-accent focus-within:ring-2 focus-within:ring-hm-focus">
                  <span aria-live="polite" className="tabular-nums">
                    {pageStart + 1}{pageCities.length > 1 && `–${pageStart + pageCities.length}`} / {cities.length} 城
                  </span>
                  <ChevronDown className="size-3" />
                  <select
                    aria-label="跳转到城市"
                    className="absolute inset-0 w-full opacity-0 cursor-pointer"
                    value={anchorCity && pageCities.some(c => c.iata === anchorCity) ? anchorCity : pageCities[0].iata}
                    onChange={event => changePage(event.target.selectedIndex)}
                  >
                    {cities.map(city => (
                      <option key={city.iata} value={city.iata}>{city.iata} · {city.name}</option>
                    ))}
                  </select>
                </label>
                <button
                  type="button"
                  aria-label="下一页城市"
                  disabled={pageStart + pageSize >= cities.length}
                  onClick={() => changePage(pageStart + pageSize)}
                  className="grid size-8 place-items-center rounded-lg enabled:cursor-pointer enabled:hover:text-hm-accent disabled:opacity-35"
                >
                  <ChevronRight className="size-4" />
                </button>
              </nav>
            )}
            <button
              type="button"
              onClick={() => setExpanded((v) => !v)}
              aria-expanded={expanded}
              className={`${hasPages ? 'h-8' : 'flex-1 h-7'} px-2 hover:bg-hm-accent/[0.06] hover:text-hm-accent transition-colors flex flex-wrap items-center justify-center gap-1.5 cursor-pointer select-none`}
            >
              {expanded ? (
                <>
                  <ChevronUp className="w-3.5 h-3.5 shrink-0" />
                  <span>收起为单行</span>
                </>
              ) : (
                <>
                  <ChevronDown className="w-3.5 h-3.5 shrink-0" />
                  <span>展开四网矩阵</span>
                  {hiddenSelected > 0 && (
                    <span className="ml-1 px-1.5 py-px rounded-full text-[9.5px] font-mono bg-hm-accent/12 text-hm-accent tabular-nums">
                      其余已选 {hiddenSelected}
                    </span>
                  )}
                  {hiddenMeta && hiddenSevere > 0 && (
                    <span
                      className={`ml-0.5 inline-flex items-center gap-1 px-1.5 py-px rounded-full text-[9.5px] font-mono tabular-nums ${hiddenMeta.badgeClass}`}
                    >
                      <span
                        aria-hidden="true"
                        className={`size-1.5 rounded-full shrink-0 ${hiddenMeta.dotClass}`}
                      />
                      <span>其余 {hiddenSevere} 异常</span>
                    </span>
                  )}
                </>
              )}
            </button>
          </div>
        )}

        {!isWideLayout && mobileFooterNote && (
          <div className="flex px-3 py-2 border-t border-[var(--hm-border)] bg-[var(--hm-surface-2)]/35 text-[11px] text-[var(--hm-muted)] items-center justify-between gap-2">
            {mobileFooterNote}
          </div>
        )}
      </div>
    </div>
  );
});
