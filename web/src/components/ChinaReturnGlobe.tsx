import { useGlobeWindow } from './GlobeMainWindow';
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Maximize2, Pause, Play } from 'lucide-react';
import { GlassButton, useIsDarkTheme } from '@/components/ui/GlassPrimitives';
import { escapeHtml, fmtLatency } from '../api';
import { ChartFullscreenModal } from './ChartFullscreenModal';
import { Globe3DCanvas, type GlobeArcItem, type GlobeNodeItem, type GlobeSelectScreenPos } from './Globe3DCanvas';
import { useIsMobile } from '../hooks/useMediaQuery';
import { useIspRotationClock } from '../hooks/useIspRotationClock';
import { chinaCity, chinaCityFromName } from '../utils/chinaCities';
import { computeFitGlobeCamera, greatCircleAngle, lonLatToVec3, placeGlobeFloatingBox, vec3ToLonLat } from '../utils/globeMath';
import {
  type LinkHealthInfo,
  type LinkHealthState,
  type LinkLiveStats,
  buildGlobeArcFlow,
  effectiveAlertState,
  formatDurationSince,
  healthStateColor,
  healthStateMeta,
  isAlertState,
  isCriticalOrOutage,
  isSevereState,
  pickWorstHealthState,
  useNowTick,
} from '../utils/linkHealth';
import {
  CHINA_RETURN_ISPS,
  CHINA_RETURN_ROTATE_MS,
  type ChinaReturnISP,
  type NormalizedRouteTier,
  chinaTargetCities,
  formatWaypointIATA,
  isChinaMainlandGatewaySource,
  normalizeChinaRouteTier,
  routeTierColor,
  routeTierName,
  summarizeIspEntryGateways,
  resolveChinaEntryGateway,
} from '../utils/chinaEntry';

export type { ChinaReturnISP };
export type ChinaReturnCityIATA = string;

export interface ChinaReturnWaypoint {
  label: string;
  code?: string;
  lat: number;
  lon: number;
  rtt_ms?: number;
  tag?: string;
  asn?: string;
}

export interface ChinaReturnRouteItem {
  key?: string;
  origin?: ChinaReturnSource;
  sourceColor?: string;
  family: 'ipv4' | 'ipv6';
  iata: ChinaReturnCityIATA;
  isp: ChinaReturnISP;
  sampleCount: number;
  status?: string;
  metricMs: number;
  p50Ms?: number;
  p95Ms?: number;
  maxMs?: number;
  lossPct: number;
  routeLabel?: string;
  routeDetail?: string;
  routeTier?: string;
  hopCount?: number;
  traceSuccess?: boolean;
  waypoints?: ChinaReturnWaypoint[];
  /** 最近 3 分钟实时探测统计（可选，透传自后端 live DTO） */
  live?: LinkLiveStats;
  /** 链路健康诊断态（可选，透传自后端 health DTO） */
  health?: LinkHealthInfo;
  /** 该路径当前是否已在下方延迟趋势图中选中对比 */
  active?: boolean;
  /** 点击目标/途经节点时切换下方延迟趋势图（与四网矩阵点击保持一致） */
  onToggleSelect?: () => void;
  /** 点击路径弧线时打开对应 MTR 路由追踪抽屉 */
  onOpenTrace?: () => void;
}

export interface ChinaReturnSource {
  id: string;
  name: string;
  iata?: string;
  lat: number;
  lon: number;
}

export interface ChinaReturnGlobeProps {
  sourceMarkers?: ChinaReturnSource[];
  onPickSource?: (id: string) => void;
  onClearSource?: () => void;
  source?: { id?: string; name: string; iata?: string; lat: number; lon: number };
  family: 'ipv4' | 'ipv6';
  metricLabel: 'P50' | 'P95' | 'MAX';
  routes: ChinaReturnRouteItem[];
  analysisRoutes?: ChinaReturnRouteItem[] | null;
  /** 受控当前展示的运营商（由页面顶部唯一控制栏统一切换，不再支持「全部」） */
  activeIsp?: ChinaReturnISP;
  onSelectIsp?: (isp: ChinaReturnISP) => void;
  /** 受控自动轮换开关（由页面顶部唯一控制栏与全屏弹窗共用） */
  autoCycle?: boolean;
  onToggleAutoCycle?: () => void;
  /** 矩阵外部悬停联动（临时聚焦对应运营商/城市，移开恢复当前运营商） */
  hoveredRoute?: { iata?: ChinaReturnCityIATA; isp: ChinaReturnISP } | null;
  /** 跨源轮播时只在选择器打开期间暂停，普通画布悬停可以继续播放。 */
  pauseOnCanvasHover?: boolean;
  /** 通知外层暂停或继续轮换。 */
  onCanvasHoverChange?: (hovering: boolean) => void;
  /** 非受控模式下当前运营商变化回调 */
  onActiveIspChange?: (isp: ChinaReturnISP) => void;
  /** 地球画布高度（全宽 Hero 默认桌面 410px，移动 280px；immersive 模式下铺满 100%） */
  height?: number | string;
  /** 沉浸式全屏舞台模式（去掉外层卡片圆角边框，由外层 ChinaISPStage 承载悬浮控制栏与分屏面板） */
  immersive?: boolean;
  /** 宽屏分屏右侧面板预留像素（与右侧面板同频缩放平移地球） */
  viewportInsetRight?: number;
  /** 顶部悬浮控制浮岛预留像素 */
  viewportInsetTop?: number;
  /** 底部悬浮运营商矩阵基线预留像素 */
  viewportInsetBottom?: number;
  /** 左上状态徽章与右上视野按钮距顶部像素偏移 */
  controlsTopOffset?: number;
  /** 左下图例条距底部像素偏移 */
  legendBottomOffset?: number;
  /** 底部悬浮矩阵展开为完整 4 行时柔和淡隐左下图例条 */
  hideLegend?: boolean;
  loading?: boolean;
  className?: string;
}

const ISP_LIST: readonly ChinaReturnISP[] = ['电信', '联通', '移动', '教育网'] as const;
const ISP_ASN_MAP: Record<ChinaReturnISP, string> = {
  电信: 'AS4134',
  联通: 'AS4837',
  移动: 'AS9808',
  教育网: 'AS4538',
};

function tierRank(tier: NormalizedRouteTier): number {
  if (tier === 'premium') return 3;
  if (tier === 'direct') return 2;
  if (tier === 'transit') return 1;
  return 0;
}

function pairEdgeKey(a: { lon: number; lat: number }, b: { lon: number; lat: number }): string {
  const ka = `${a.lat.toFixed(1)},${a.lon.toFixed(1)}`;
  const kb = `${b.lat.toFixed(1)},${b.lon.toFixed(1)}`;
  return ka < kb ? `${ka}|${kb}` : `${kb}|${ka}`;
}

/**
 * 全宽沉浸式中国四网真实回国多跳路由 3D 地球组件（管理端与游客端共用）：
 * - 极简无冗余卡片头/底栏：协议栈与运营商切换统一收口至页面顶部控制栏（不含「全部」）；
 * - 默认不旋转，基于球面最小包围圆定格在饱满的最优回国视角，保留接力流光、尾迹与脉冲动效；
 * - 严格区分三类地理点位：◉ 中国入境第一跳口岸（双同心靶心 + 实底高亮标 + 脉冲）、● 普通终点、○ 中间途经点；
 * - 线路等级配色：Premium 琥珀金 / Direct 澄澈蓝 / Tier-1 灰黑色。
 */
export const ChinaReturnGlobe: React.FC<ChinaReturnGlobeProps> = React.memo(({
  source,
  sourceMarkers, onPickSource, onClearSource,
  family,
  metricLabel,
  routes,
  analysisRoutes,
  activeIsp,
  onSelectIsp,
  autoCycle,
  onToggleAutoCycle,
  hoveredRoute,
  onCanvasHoverChange,
  pauseOnCanvasHover = true,
  onActiveIspChange,
  height,
  immersive = false,
  viewportInsetRight = 0,
  viewportInsetTop = 0,
  viewportInsetBottom = 0,
  controlsTopOffset,
  legendBottomOffset,
  hideLegend = false,
  loading = false,
  className = '',
}) => {
  const globeWindow = useGlobeWindow();
  const isMobile = useIsMobile();

  const light = !useIsDarkTheme();

  const prefersReducedMotion =
    typeof window !== 'undefined' &&
    Boolean(window.matchMedia?.('(prefers-reduced-motion: reduce)').matches);

  const familyRoutes = useMemo(
    () => routes.filter((r) => r.family === family && chinaCity(r.iata)),
    [routes, family]
  );

  // The comparison uses the chart's full source/target keys, independent of the active matrix tab.
  const comparing = analysisRoutes != null;
  const displayedRoutes = useMemo(() => {
    if (!analysisRoutes) return familyRoutes;
    const current = new Map(routes.map(route => [route.key, route]));
    return analysisRoutes.filter(route => chinaCity(route.iata)).map(route => {
      const live = current.get(route.key);
      return {
        ...route, metricMs: (metricLabel === 'P95' ? route.p95Ms : metricLabel === 'MAX' ? route.maxMs : route.p50Ms) ?? 0,
        onOpenTrace: live?.onOpenTrace ?? route.onOpenTrace,
        onToggleSelect: route.onToggleSelect ?? live?.onToggleSelect,
      };
    });
  }, [analysisRoutes, familyRoutes, routes, metricLabel]);
  const destinations = useMemo(() => chinaTargetCities(displayedRoutes), [displayedRoutes]);
  const selectedRoutes = useMemo(() => displayedRoutes.filter(route => route.active), [displayedRoutes]);
  const comparisonSources = useMemo(() => {
    const sources = new Map<string, { host: ChinaReturnSource; color?: string }>();
    for (const route of selectedRoutes) {
      if (route.origin) sources.set(route.origin.id, { host: route.origin, color: route.sourceColor });
    }
    return Array.from(sources.values());
  }, [selectedRoutes]);
  const colorBySource = comparisonSources.length > 0 && comparisonSources.every(s => s.color);
  const selectionKey = comparing ? JSON.stringify(selectedRoutes.map(route => route.key).sort()) : '';

  const availableIsps = useMemo<ChinaReturnISP[]>(() => {
    const present = new Set(familyRoutes.map((r) => r.isp));
    const list = ISP_LIST.filter((isp) => present.has(isp));
    return list.length > 0 ? list : [...ISP_LIST];
  }, [familyRoutes]);

  const isControlledIsp = activeIsp !== undefined && onSelectIsp !== undefined;
  const [internalIsp, setInternalIsp] = useState<ChinaReturnISP>('电信');
  const [internalAutoCycle, setInternalAutoCycle] = useState<boolean>(() => !prefersReducedMotion);
  const [fsOpen, setFsOpen] = useState(false);
  const [wrapHovered, setWrapHovered] = useState(false);
  const globeWrapRef = useRef<HTMLDivElement | null>(null);
  const [wrapSize, setWrapSize] = useState<{ w: number; h: number }>(() => ({
    w: isMobile ? 360 : 1200,
    h: typeof height === 'number' ? height : isMobile ? 310 : 680,
  }));
  const hasAnyIncidentTime = useMemo(
    () =>
      displayedRoutes.some((r) => {
        const st = effectiveAlertState(r.health);
        return (
          (r.health?.started_at_ms != null && isAlertState(st)) ||
          (r.health?.recovered_at_ms != null && st === 'recovering')
        );
      }),
    [displayedRoutes]
  );
  const nowTickMs = useNowTick(30000, hasAnyIncidentTime);
  const effectiveNowMs = hasAnyIncidentTime ? nowTickMs : 0;

  // 各运营商最差健康态（用于非受控轮换 ×1.5 驻留与全屏 ISP 切换微点；严格排除 suppressed 链路）
  const ispWorstHealthMap = useMemo<Partial<Record<ChinaReturnISP, LinkHealthState>>>(() => {
    const map: Partial<Record<ChinaReturnISP, LinkHealthState>> = {};
    for (const isp of ISP_LIST) {
      const states = familyRoutes.filter((r) => r.isp === isp).map((r) => effectiveAlertState(r.health));
      const worst = pickWorstHealthState(states);
      if (worst !== 'unknown') map[isp] = worst;
    }
    return map;
  }, [familyRoutes]);

  useEffect(() => {
    const el = globeWrapRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const measure = () => {
      const w = Math.round(el.clientWidth);
      const h = Math.round(el.clientHeight);
      if (w > 120) {
        setWrapSize((prev) =>
          Math.abs(prev.w - w) >= 24 || (h > 120 && Math.abs(prev.h - h) >= 24)
            ? { w, h: h > 120 ? h : prev.h }
            : prev
        );
      }
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const resolvedSelectedIsp = isControlledIsp ? activeIsp : internalIsp;
  const resolvedAutoCycle = autoCycle !== undefined ? autoCycle : internalAutoCycle;

  // 非受控兜底自动轮换（复用统一 useIspRotationClock；受控时完全禁用）
  useEffect(() => {
    if (isControlledIsp) return;
    if (!availableIsps.includes(internalIsp)) {
      setInternalIsp(availableIsps[0]);
    }
  }, [isControlledIsp, availableIsps, internalIsp]);

  useIspRotationClock({
    items: availableIsps,
    activeItem: internalIsp,
    onAdvance: setInternalIsp,
    enabled: !isControlledIsp && internalAutoCycle,
    hovered: wrapHovered || Boolean(hoveredRoute),
    basePeriodMs: CHINA_RETURN_ROTATE_MS,
    itemHealthMap: ispWorstHealthMap,
    resetKey: `${source?.name || ''}|${family}`,
  });

  const effectiveIsp: ChinaReturnISP = hoveredRoute?.isp ?? (
    availableIsps.includes(resolvedSelectedIsp) ? resolvedSelectedIsp : availableIsps[0]
  );
  const focusedCity: ChinaReturnCityIATA | null = comparing ? null : hoveredRoute?.iata ?? null;

  useEffect(() => {
    onActiveIspChange?.(effectiveIsp);
  }, [effectiveIsp, onActiveIspChange]);

  const handlePickIsp = useCallback(
    (isp: ChinaReturnISP) => {
      if (onSelectIsp) {
        onSelectIsp(isp);
      } else {
        setInternalIsp(isp);
        setInternalAutoCycle(false);
      }
    },
    [onSelectIsp]
  );

  const handleToggleCycle = useCallback(() => {
    if (onToggleAutoCycle) {
      onToggleAutoCycle();
    } else {
      setInternalAutoCycle((v) => !v);
    }
  }, [onToggleAutoCycle]);

  const isDomesticSource = useMemo(() => isChinaMainlandGatewaySource(source), [source]);

  const inlineHeight: number | string = immersive ? '100%' : height ?? 'var(--hm-globe-stage-height, 65dvh)';
  const numericHeight = typeof height === 'number' ? height : wrapSize.h;

  // 基准选中运营商（不随临时 hover 抖动；确保当前选中运营商的所有长距绕行途经点与弧段中点完整留在安全视野内）
  const stableSelectedIsp: ChinaReturnISP = availableIsps.includes(resolvedSelectedIsp)
    ? resolvedSelectedIsp
    : availableIsps[0];

  const fitPtsSignature = useMemo(() => {
    const uniq = new Set<string>();
    const hasSrc = Boolean(source && (source.lat !== 0 || source.lon !== 0));
    const srcKey = hasSrc && source ? `${source.lat.toFixed(2)},${source.lon.toFixed(2)}` : '';
    const addMidPoint = (a: { lat: number; lon: number }, b: { lat: number; lon: number }) => {
      const ang = greatCircleAngle(a, b);
      if (ang < 0.72) return;
      const va = lonLatToVec3(a.lon, a.lat);
      const vb = lonLatToVec3(b.lon, b.lat);
      const mx = va[0] + vb[0];
      const my = va[1] + vb[1];
      const mz = va[2] + vb[2];
      if (Math.hypot(mx, my, mz) < 1e-4) return;
      const mid = vec3ToLonLat([mx, my, mz]);
      uniq.add(`${mid.lat.toFixed(1)},${mid.lon.toFixed(1)}`);
    };

    if (comparing) {
      for (const r of selectedRoutes) {
        const chain = [r.origin, ...(r.waypoints ?? []), chinaCity(r.iata)].filter(
          (p): p is NonNullable<typeof p> => Boolean(p && Number.isFinite(p.lat) && Number.isFinite(p.lon) && (p.lat || p.lon)));
        for (const p of chain) uniq.add(`${p.lat.toFixed(2)},${p.lon.toFixed(2)}`);
        for (let i = 1; i < chain.length; i++) addMidPoint(chain[i - 1], chain[i]);
      }
      return `|${Array.from(uniq).sort().join(';')}`;
    }
    let baseSpan = 0;
    for (const city of destinations) {
      uniq.add(`${city.lat.toFixed(2)},${city.lon.toFixed(2)}`);
      if (source && hasSrc) baseSpan = Math.max(baseSpan, greatCircleAngle(source, city));
    }
    const maxWpAng = baseSpan < 1.65 ? Math.max(1.18, baseSpan * 1.42) : Math.PI;
    for (const r of familyRoutes) {
      const isCurrentIsp = r.isp === stableSelectedIsp;
      const dst = chinaCity(r.iata);
      if (!dst) continue;
      const validWps = Array.isArray(r.waypoints)
        ? r.waypoints.filter((wp) => Number.isFinite(wp.lat) && Number.isFinite(wp.lon) && (wp.lat !== 0 || wp.lon !== 0))
        : [];
      for (const wp of validWps) {
        if (!isCurrentIsp && hasSrc && source) {
          const dSrc = greatCircleAngle(source, wp);
          if (Math.max(dSrc, greatCircleAngle(dst, wp)) > maxWpAng) continue;
        }
        uniq.add(`${wp.lat.toFixed(1)},${wp.lon.toFixed(1)}`);
      }
      if (isCurrentIsp && hasSrc && source) {
        const chain: Array<{ lat: number; lon: number }> = [source, ...validWps, dst];
        for (let i = 0; i + 1 < chain.length; i++) {
          addMidPoint(chain[i], chain[i + 1]);
        }
      }
    }
    return `${srcKey}|${Array.from(uniq).sort().join(';')}`;
  }, [source?.lat, source?.lon, familyRoutes, destinations, stableSelectedIsp, comparing, selectedRoutes]);

  // 按真实起终点、途经点和长弧中点适配可视区，未提供目标的城市不影响缩放。
  const { cameraTarget, fsCameraTarget, resetKey } = useMemo(() => {
    const pts: Array<{ lon: number; lat: number }> = [];
    const [srcPart, wpPart] = fitPtsSignature.split('|');
    if (srcPart) {
      const [sla, slo] = srcPart.split(',').map(Number);
      if (Number.isFinite(sla) && Number.isFinite(slo)) {
        pts.push({ lon: slo, lat: sla });
      }
    }
    if (wpPart) {
      for (const seg of wpPart.split(';')) {
        if (!seg) continue;
        const [wla, wlo] = seg.split(',').map(Number);
        if (Number.isFinite(wla) && Number.isFinite(wlo)) {
          pts.push({ lon: wlo, lat: wla });
        }
      }
    }
    let maxSpan = 0;
    for (let i = 0; i < pts.length; i++) {
      for (let j = i + 1; j < pts.length; j++) {
        const d = greatCircleAngle(pts[i], pts[j]);
        if (d > maxSpan) maxSpan = d;
      }
    }
    const maxLat = maxSpan > 1.72 ? 68 : 50;
    const effW = Math.max(240, wrapSize.w - Math.max(0, viewportInsetRight));
    const effH = Math.max(40, numericHeight - Math.max(0, viewportInsetTop) - Math.max(0, viewportInsetBottom));
    const aspect = effW / effH;
    // 扣除左右 IATA 标签胶囊与上下弧顶呼吸留白，保证分屏/窄栏/长弧均不裁切
    const hFill = isMobile
      ? Math.max(0.68, Math.min(0.82, (effW - 56) / effW))
      : Math.max(0.64, Math.min(0.84, (effW - 96) / effW));
    const vFill = isMobile
      ? Math.max(0.68, Math.min(0.84, (effH - 48) / effH))
      : Math.max(0.66, Math.min(0.84, (effH - 68) / effH));
    const cam = computeFitGlobeCamera(pts, {
      minZoom: isMobile ? 0.86 : 0.78,
      maxZoom: isMobile ? 4.2 : 5.2,
      fillRatio: 0.84,
      aspect,
      horizontalFillRatio: hFill,
      verticalFillRatio: vFill,
      minLat: 4,
      maxLat,
    });
    const fsCam = computeFitGlobeCamera(pts, {
      minZoom: 0.82,
      maxZoom: 4.8,
      fillRatio: 0.84,
      aspect: 1.8,
      horizontalFillRatio: 0.80,
      verticalFillRatio: 0.82,
      minLat: 4,
      maxLat,
    });
    const rk = comparing ? `cn-analysis|${selectionKey}` : `cn-ret|${source?.name || ''}|${srcPart}|${family}`;
    return { cameraTarget: cam, fsCameraTarget: fsCam, resetKey: rk };
  }, [
    fitPtsSignature, comparing, selectionKey,
    wrapSize.w,
    numericHeight,
    viewportInsetRight,
    viewportInsetTop,
    viewportInsetBottom,
    isMobile,
    source?.name,
    family,
  ]);

  // 构造 3D 多段大圆弧、空心途经点（○）、普通终点（●）与重点入境第一跳口岸（◉）
  const {
    arcs,
    nodes,
    waypointCount,
    tracedCount,
    primaryTierColor,
    activeAlertCount,
    activeWorstState,
  } = useMemo(() => {
    const hasSrc = Boolean(source && (source.lat !== 0 || source.lon !== 0));
    const nextArcs: GlobeArcItem[] = [];
    const nextNodes: GlobeNodeItem[] = [];

    const activeRoutes = comparing ? selectedRoutes : displayedRoutes.filter(r => r.isp === effectiveIsp);
    const ghostRoutes = displayedRoutes.filter(r => comparing ? !r.active : r.isp !== effectiveIsp);

    const gwSummary = summarizeIspEntryGateways(comparing ? activeRoutes.filter(r => !isChinaMainlandGatewaySource(r.origin)) : activeRoutes, !comparing && isDomesticSource);
    const gatewaySet = new Set<ChinaReturnCityIATA>(gwSummary.gateways);

    let traced = 0;
    let bestIspTier: NormalizedRouteTier = 'unknown';
    let curAlerts = 0;
    const activeStates: Array<LinkHealthState | undefined> = [];

    for (const r of activeRoutes) {
      if (r.traceSuccess || r.routeLabel) traced++;
      const t = normalizeChinaRouteTier(r.routeTier, r.routeLabel, r.traceSuccess);
      if (tierRank(t) > tierRank(bestIspTier)) bestIspTier = t;
      const st = effectiveAlertState(r.health);
      activeStates.push(st);
      if (isSevereState(st)) curAlerts++;
    }
    const worstActive = pickWorstHealthState(activeStates);

    // 统计重合边以施加微幅扇形侧偏，避免同经由线路完全重叠
    const edgeTotal = new Map<string, number>();
    const edgeSeen = new Map<string, number>();
    const preparedChains = activeRoutes.map((r) => {
      const dst = chinaCity(r.iata);
      const wps = (r.waypoints || []).filter(
        (w) => Number.isFinite(w.lat) && Number.isFinite(w.lon) && (w.lat !== 0 || w.lon !== 0)
      );
      const pts: Array<{ lon: number; lat: number; label: string; wp?: ChinaReturnWaypoint }> = [];
      const origin = r.origin ?? source;
      if (origin && (origin.lat || origin.lon)) {
        pts.push({ lon: origin.lon, lat: origin.lat, label: origin.iata || origin.name });
      }
      for (const w of wps) {
        pts.push({ lon: w.lon, lat: w.lat, label: w.label, wp: w });
      }
      if (dst) {
        pts.push({ lon: dst.lon, lat: dst.lat, label: dst.name });
      }
      for (let i = 0; i + 1 < pts.length; i++) {
        if (Math.abs(pts[i].lat - pts[i + 1].lat) < 0.08 && Math.abs(pts[i].lon - pts[i + 1].lon) < 0.08) {
          continue;
        }
        const ek = pairEdgeKey(pts[i], pts[i + 1]);
        edgeTotal.set(ek, (edgeTotal.get(ek) || 0) + 1);
      }
      return { r, dst, wps, pts, origin };
    });

    // 背景线路只绘制独有的边，共用路径段由高亮线路绘制。
    {
      const seenGhostEdges = new Set<string>();
      for (const r of ghostRoutes) {
        const origin = r.origin ?? source;
        if (!origin || !(origin.lat || origin.lon)) continue;
        const dst = chinaCity(r.iata);
        if (!dst) continue;
        const wps = (r.waypoints || []).filter(
          (w) => Number.isFinite(w.lat) && Number.isFinite(w.lon) && (w.lat !== 0 || w.lon !== 0)
        );
        const chain: Array<{ lon: number; lat: number }> = [
          { lon: origin.lon, lat: origin.lat },
          ...wps.map((w) => ({ lon: w.lon, lat: w.lat })),
          { lon: dst.lon, lat: dst.lat },
        ];
        const tier = normalizeChinaRouteTier(r.routeTier, r.routeLabel, r.traceSuccess);
        const col = routeTierColor(tier, light);
        for (let i = 0; i + 1 < chain.length; i++) {
          const a = chain[i];
          const b = chain[i + 1];
          if (Math.abs(a.lat - b.lat) < 0.08 && Math.abs(a.lon - b.lon) < 0.08) continue;
          const edge = pairEdgeKey(a, b);
          if (edgeTotal.has(edge)) continue;
          const ek = `${edge}|${tier}`;
          if (seenGhostEdges.has(ek)) continue;
          seenGhostEdges.add(ek);
          nextArcs.push({
            id: `ghost:${r.key ?? r.isp + r.iata}:${i}`,
            from: a,
            to: b,
            color: col,
            width: comparing ? 1.4 : 0.9,
            opacity: comparing ? (light ? 0.14 : 0.13) : focusedCity ? 0.05 : 0.12,
            dashed: tier === 'unknown',
            animated: false,
            data: r,
            tooltipHtml: `${escapeHtml(origin.name)} → ${dst.iata} · ${escapeHtml(dst.name)}${escapeHtml(r.isp)}`,
          });
        }
      }
    }

    // 3. 同一城市只画一个目标点。只有真实途经、没有配置目标的城市仍画空心中转点。
    const wpAgg = new Map<
      string,
      {
        label: string;
        code?: string;
        lat: number;
        lon: number;
        color: string;
        bestTierRank: number;
        highlighted: boolean;
        routes: ChinaReturnRouteItem[];
        hits: Array<{
          cityName: string;
          isp: ChinaReturnISP;
          routeLabel: string;
          color: string;
          rttMs?: number;
          tag?: string;
          asn?: string;
        }>;
      }
    >();

    const dstAgg = new Map<ChinaReturnCityIATA, ChinaReturnRouteItem[]>();
    for (const city of destinations) dstAgg.set(city.iata, []);

    const tagBg = light ? 'rgba(15,23,42,0.06)' : 'rgba(255,255,255,0.10)';
    const tagFg = light ? '#475569' : '#94a3b8';

    preparedChains.forEach(({ r, dst, wps, pts, origin }, rIdx) => {
      if (!dst) return;
      dstAgg.get(r.iata)?.push(r);

      const tier = normalizeChinaRouteTier(r.routeTier, r.routeLabel, r.traceSuccess);
      const col = routeTierColor(tier, light);
      const isCityFocused = comparing || focusedCity === r.iata;
      const isDimmed = Boolean(focusedCity && !isCityFocused);
      const entryGw = isChinaMainlandGatewaySource(origin) ? null : resolveChinaEntryGateway(r);

      const rttStr =
        r.sampleCount > 0 ? escapeHtml(fmtLatency(r.metricMs, r.lossPct, r.status)) : '暂无样本';
      const lossStr = r.sampleCount > 0 ? `${Number(r.lossPct || 0).toFixed(1)}%` : '—';
      const pathText =
        wps.length > 0
          ? `${escapeHtml(origin?.iata || 'SRC')} → ${wps.map((w) => escapeHtml(formatWaypointIATA(w))).join(' → ')} → ${dst.iata}`
          : `${escapeHtml(origin?.iata || 'SRC')} → ${dst.iata} (${r.traceSuccess || r.routeLabel ? 'Direct' : '待追踪'})`;
      const gwNote = entryGw
        ? `<div style="font-size:9.5px;opacity:.76;margin-top:2px">◉ 入境第一跳：<b style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${entryGw}</b></div>`
        : '';
      const flow = buildGlobeArcFlow(r.live, r.health);
      const rState = effectiveAlertState(r.health);
      const rMeta = healthStateMeta(rState);
      const rStateCol = light ? rMeta.lightColor : rMeta.darkColor;
      const showLiveNote = Boolean(r.live && r.live.samples > 0 && rState !== 'unknown');
      let liveNoteHtml = '';
      if (showLiveNote && r.live) {
        const winMin = Math.max(1, Math.round((r.live.window_sec || 180) / 60));
        const liveP50 =
          rState === 'outage'
            ? '中断'
            : r.live.p50_ms > 0 && r.live.loss_pct < 100
              ? `${r.live.p50_ms.toFixed(1)}ms`
              : '超时';
        const parts: string[] = [`实时(${winMin}m) <b>${escapeHtml(liveP50)}</b>`];
        if (r.health?.ratio && r.health.ratio >= 1.15 && rState !== 'outage') {
          parts.push(`×${r.health.ratio.toFixed(1)}`);
        }
        if (r.live.jitter_ms > 0.5 && (isAlertState(rState) || r.live.jitter_ms >= 10)) {
          parts.push(`抖动 ±${Math.round(r.live.jitter_ms)}ms`);
        }
        if (r.live.loss_pct >= 0.5 || rState === 'lossy' || rState === 'outage') {
          parts.push(`PLR ${r.live.loss_pct.toFixed(1)}%`);
        }
        if (r.health?.baseline_p50_ms && r.health.baseline_p50_ms > 0 && isAlertState(rState)) {
          parts.push(`基线 ${Math.round(r.health.baseline_p50_ms)}ms`);
        }
        if (r.health?.stretch && r.health.stretch >= 1.25 && rState !== 'outage') {
          parts.push(`RTT ×${r.health.stretch.toFixed(2)}`);
        }
        const durText =
          isAlertState(rState) && r.health?.started_at_ms && effectiveNowMs > 0
            ? formatDurationSince(r.health.started_at_ms, effectiveNowMs)
            : '';
        if (durText) {
          parts.push(`已持续 ${escapeHtml(durText)}`);
        }
        const badgeHtml =
          isAlertState(rState) || rState === 'recovering'
            ? `<span style="font-size:9px;padding:0 5px;border-radius:99px;background:${rStateCol}1f;color:${rStateCol};font-weight:600;margin-right:4px">${escapeHtml(rMeta.label)}</span>`
            : '';
        liveNoteHtml = `<div style="font-size:10px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;margin-top:3px;padding-top:3px;border-top:1px solid ${light ? 'rgba(15,23,42,0.07)' : 'rgba(255,255,255,0.09)'};color:${isSevereState(rState) ? rStateCol : 'inherit'};opacity:${isSevereState(rState) ? 0.96 : 0.82};line-height:1.4">${badgeHtml}${parts.join(' · ')}</div>`;
      }
      const arcHint = r.onOpenTrace
        ? `<div style="font-size:9.5px;opacity:.58;margin-top:3px">点击路径查看路由追踪</div>`
        : '';
      const arcTooltip = `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;font-weight:600;font-size:12px;margin-bottom:3px">
        <span>${comparing && origin ? escapeHtml(origin.name) + ' → ' : ''}<span style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${dst.iata}</span> · ${escapeHtml(r.isp)}</span>
        <span style="font-size:9.5px;padding:0 5px;border-radius:99px;background:${col}1f;color:${col};font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escapeHtml(r.routeLabel || routeTierName(tier))}</span>
      </div>
      <div style="font-size:10.5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;display:flex;gap:8px;opacity:.85">
        <span>${escapeHtml(metricLabel)} <b>${rttStr}</b></span>
        <span>PLR ${lossStr}</span>
        ${r.hopCount ? `<span>${r.hopCount} 跳</span>` : ''}
      </div>${liveNoteHtml}
      <div style="font-size:10px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;opacity:.78;margin-top:3px;line-height:1.35">${pathText}</div>${gwNote}${arcHint}`;

      // 按累计大圆弧长分配接力区间 [r0, r1]，使光点匀速流畅穿越每一跳
      const segs: Array<{ a: { lon: number; lat: number }; b: { lon: number; lat: number }; len: number }> = [];
      let totalLen = 0;
      for (let i = 0; i + 1 < pts.length; i++) {
        const a = pts[i];
        const b = pts[i + 1];
        if (Math.abs(a.lat - b.lat) < 0.08 && Math.abs(a.lon - b.lon) < 0.08) continue;
        const ang = Math.max(0.015, greatCircleAngle(a, b));
        segs.push({ a, b, len: ang });
        totalLen += ang;
      }

      const ispIdx = ISP_LIST.indexOf(r.isp);
      const routePhase = (rIdx * 0.31 + (ispIdx >= 0 ? ispIdx * 0.07 : 0)) % 1;

      let acc = 0;
      segs.forEach((seg, sIdx) => {
        const ek = pairEdgeKey(seg.a, seg.b);
        const totalOnEdge = edgeTotal.get(ek) || 1;
        const seenIdx = edgeSeen.get(ek) || 0;
        edgeSeen.set(ek, seenIdx + 1);
        // 多城共用同一段骨干时限制总扇面宽度，避免偏移量随目标数量无限增长。
        const offset = totalOnEdge > 1
          ? (seenIdx - (totalOnEdge - 1) / 2) * Math.min(0.42, 0.84 / (totalOnEdge - 1))
          : 0;

        const r0 = totalLen > 0 ? acc / totalLen : 0;
        acc += seg.len;
        const r1 = totalLen > 0 ? acc / totalLen : 1;

        const baseW = tier === 'premium' ? 2.45 : tier === 'direct' ? 2.15 : 2.05;

        const isOutageFlow = flow?.state === 'outage';
        nextArcs.push({
          id: `cnarc:${r.key ?? r.isp + r.iata}:${sIdx}`,
          from: seg.a,
          to: seg.b,
          color: colorBySource ? r.sourceColor! : col,
          width: isCityFocused ? baseW + 0.95 : isDimmed ? Math.max(1.25, baseW - 0.7) : baseW,
          opacity: isDimmed
            ? light
              ? 0.14
              : 0.13
            : isCityFocused
              ? 1
              : tier === 'unknown'
                ? 0.52
                : light
                  ? 0.94
                  : 0.92,
          dashed: tier === 'unknown' && !isOutageFlow,
          altitude: Math.min(0.16, Math.max(0.018, seg.len * 0.08)),
          lateralOffset: offset,
          highlighted: isDimmed ? false : isCityFocused || tier === 'premium',
          animated: !isDimmed && (tier !== 'unknown' || isOutageFlow),
          phaseOffset: routePhase,
          segmentRange: segs.length > 1 ? [r0, r1] : undefined,
          trail: !isDimmed,
          flow,
          flowGroupId: `cnchain:${r.key ?? r.isp + r.iata}`,
          totalArcAngleRad: totalLen,
          tooltipHtml: arcTooltip,
          data: r,
        });
      });

      for (const w of wps) {
        const city = chinaCity(w.code) ?? chinaCityFromName(w.label);
        const key = (city?.iata || w.code || `${w.lat.toFixed(1)},${w.lon.toFixed(1)}`).toUpperCase();
        if (dstAgg.has(key)) continue;
        const rk = tierRank(tier);
        let rec = wpAgg.get(key);
        if (!rec) {
          rec = {
            label: w.label,
            code: city?.iata || w.code,
            lat: w.lat,
            lon: w.lon,
            color: col,
            bestTierRank: rk,
            highlighted: isCityFocused,
            routes: [],
            hits: [],
          };
          wpAgg.set(key, rec);
        } else {
          if (isCityFocused) {
            rec.highlighted = true;
            rec.color = col;
          } else if (!rec.highlighted && rk > rec.bestTierRank) {
            rec.bestTierRank = rk;
            rec.color = col;
          }
        }
        if (!rec.routes.includes(r)) {
          rec.routes.push(r);
        }
        rec.hits.push({
          cityName: dst.iata,
          isp: r.isp,
          routeLabel: r.routeLabel || routeTierName(tier),
          color: col,
          rttMs: w.rtt_ms,
          tag: w.tag,
          asn: w.asn,
        });
      }
    });

    // 4. 空心中间途经跳点（○，统一展示标准 IATA 机场代码）
    wpAgg.forEach((rec, key) => {
      const iataCode = formatWaypointIATA(rec);
      const rows = rec.hits.slice(0, 5).map((h) => {
        const meta = [h.tag, h.asn].filter(Boolean).join(' · ');
        const rtt = h.rttMs && h.rttMs > 0 ? `${h.rttMs.toFixed(1)}ms` : '';
        return `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;font-size:10.5px;margin-top:2.5px">
          <span style="display:inline-flex;align-items:center;gap:4px">
            <span style="width:6px;height:6px;border-radius:99px;border:1.5px solid ${h.color};display:inline-block;flex-shrink:0"></span>
            <span>→ <span style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-weight:600">${escapeHtml(h.cityName)}</span> ${escapeHtml(h.isp)}</span>
            ${meta ? `<span style="opacity:.6;font-size:9.5px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escapeHtml(meta)}</span>` : ''}
          </span>
          <span style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-weight:600;color:${h.color};white-space:nowrap">${escapeHtml(rtt || h.routeLabel)}</span>
        </div>`;
      });
      const more =
        rec.hits.length > 5
          ? `<div style="opacity:.6;font-size:9.5px;margin-top:2px">另有 ${rec.hits.length - 5} 条路由经过…</div>`
          : '';
      const wpSelectable = rec.routes.some((rt) => Boolean(rt.onToggleSelect));
      const wpHint = wpSelectable
        ? `<div style="font-size:9.5px;opacity:.58;margin-top:3px">点击节点切换经过路径延迟图</div>`
        : '';
      const tip = `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;font-weight:600;font-size:11.5px;margin-bottom:2px">
        <span style="display:inline-flex;align-items:center;gap:5px"><span style="width:7px;height:7px;border-radius:99px;border:1.8px solid ${rec.color};display:inline-block"></span><span style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escapeHtml(iataCode)}</span></span>
        <span style="font-size:9px;padding:0 4px;border-radius:4px;background:${tagBg};color:${tagFg}">${gatewaySet.has(key) ? '入境第一跳' : '途经'}</span>
      </div>${rows.join('')}${more}${wpHint}`;

      nextNodes.push({
        id: `wp:${key}`,
        lon: rec.lon,
        lat: rec.lat,
        label: iataCode,
        labelTone: 'waypoint',
        hollow: true,
        color: rec.color,
        size: rec.highlighted ? 5.0 : 4.2,
        borderWidth: rec.highlighted ? 2.2 : 1.9,
        highlighted: rec.highlighted,
        priority: rec.highlighted ? 52 : 28,
        tooltipHtml: tip,
        data: wpSelectable ? { kind: 'waypoint' as const, routes: rec.routes } : undefined,
      });
    });

    // 5. 仅绘制至少有一条实际目标线路的城市，未聚焦的运营商保留淡化的背景线路。
    for (const meta of destinations) {
      const c = meta.iata;
      const items = dstAgg.get(c) || [];
      const gateway = gwSummary.gateways.find(gw => gw === c);
      const isGateway = Boolean(gateway);
      const carriedCities = gateway ? gwSummary.carriedByGateway[gateway] : [];

      // 若该口岸同时承接其他城市路由，取所承接路由中的最高等级色彩
      let topTier: NormalizedRouteTier = 'unknown';
      for (const it of items) {
        const t = normalizeChinaRouteTier(it.routeTier, it.routeLabel, it.traceSuccess);
        if (tierRank(t) > tierRank(topTier)) topTier = t;
      }
      if (isGateway && topTier === 'unknown') {
        for (const r of activeRoutes) {
          if (!isChinaMainlandGatewaySource(r.origin ?? source) && resolveChinaEntryGateway(r) === c) {
            const t = normalizeChinaRouteTier(r.routeTier, r.routeLabel, r.traceSuccess);
            if (tierRank(t) > tierRank(topTier)) topTier = t;
          }
        }
      }
      const col = routeTierColor(topTier, light);
      const isCityFocused = comparing ? items.length > 0 : focusedCity === c;
      const isFocusedGateway = comparing ? isGateway : Boolean(focusedCity && gwSummary.entryByDest[focusedCity] === c);
      const isDimmed = comparing || focusedCity
        ? !isCityFocused && !isFocusedGateway
        : !items.length && !isGateway;
      const primaryItem = items[0] ?? (comparing
        ? ghostRoutes.find(r => r.iata === c && r.isp === effectiveIsp && r.origin?.id === source?.id && r.onToggleSelect)
        : undefined);

      const cityWorstState = pickWorstHealthState(items.map((it) => effectiveAlertState(it.health)));
      const cityIsCrit = isCriticalOrOutage(cityWorstState);
      const cityIsSevere = isSevereState(cityWorstState);
      const cityRingColor =
        !isDimmed && cityIsSevere ? healthStateColor(cityWorstState, light) : undefined;

      const rows = (items.length || !primaryItem ? items : [primaryItem]).map((it) => {
        const t = normalizeChinaRouteTier(it.routeTier, it.routeLabel, it.traceSuccess);
        const tc = routeTierColor(t, light);
        const itState = effectiveAlertState(it.health);
        const itSevere = isSevereState(itState);
        const itMeta = healthStateMeta(itState);
        const itCol = light ? itMeta.lightColor : itMeta.darkColor;
        const rtt =
          itSevere && it.live
            ? itState === 'outage'
              ? '中断'
              : `实时 ${it.live.p50_ms.toFixed(0)}ms`
            : it.sampleCount > 0
              ? fmtLatency(it.metricMs, it.lossPct, it.status)
              : '暂无样本';
        const durText =
          isAlertState(itState) && it.health?.started_at_ms && effectiveNowMs > 0
            ? formatDurationSince(it.health.started_at_ms, effectiveNowMs)
            : '';
        const via =
          itSevere && durText
            ? `${itMeta.shortLabel} ${durText}`
            : it.waypoints && it.waypoints.length > 0
              ? `via ${it.waypoints.map((w) => formatWaypointIATA(w)).join(' → ')}`
              : it.traceSuccess
                ? 'Direct'
                : '待追踪';
        const stateDot =
          isAlertState(itState) || itState === 'recovering'
            ? `<span style="width:5px;height:5px;border-radius:99px;background:${itCol};display:inline-block"></span>`
            : '';
        return `<div style="display:flex;align-items:center;justify-content:space-between;gap:10px;font-size:10.5px;margin-top:2.5px">
          <span style="display:inline-flex;align-items:center;gap:4px">
            <span style="width:6px;height:6px;border-radius:99px;background:${tc};display:inline-block"></span>
            <span>${it.origin ? escapeHtml(it.origin.name) + ' → ' : ''}${escapeHtml(it.isp)}</span>
            <span style="font-size:9px;padding:0 4px;border-radius:4px;background:${tc}1f;color:${tc};font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escapeHtml(it.routeLabel || routeTierName(t))}</span>
            ${stateDot}
          </span>
          <span style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;white-space:nowrap"><b style="${itSevere ? `color:${itCol}` : ''}">${escapeHtml(rtt)}</b> <span style="opacity:.68;font-size:9.5px">${escapeHtml(via)}</span></span>
        </div>`;
      });

      const gatewayBadge = isGateway
        ? `<span style="font-size:9px;padding:1px 6px;border-radius:99px;background:${col}1f;color:${col};font-weight:600;white-space:nowrap">◉ 入境第一跳</span>`
        : `<span style="font-size:9px;padding:1px 5px;border-radius:4px;background:${tagBg};color:${tagFg}">终点</span>`;
      const carriedLabel = carriedCities.length > 6
        ? `${carriedCities.slice(0, 5).join(' / ')} 等 ${carriedCities.length} 城`
        : carriedCities.join(' / ');
      const gatewayCarryNote =
        isGateway && carriedCities.length > 0
          ? `<div style="font-size:9.5px;opacity:.74;margin-top:4px;padding-top:3px;border-top:1px solid ${light ? 'rgba(15,23,42,0.07)' : 'rgba(255,255,255,0.09)'}">◉ 承接${comparing ? '已选线路' : escapeHtml(effectiveIsp)}回国入口：<b style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escapeHtml(carriedLabel)}</b></div>`
          : '';
      const activeTag = primaryItem?.active
        ? `<span style="font-size:9px;padding:1px 5px;border-radius:99px;background:${light ? 'rgba(0,122,255,0.12)' : 'rgba(10,132,255,0.22)'};color:${light ? '#0066D6' : '#64B5FF'};font-weight:600;white-space:nowrap">已选趋势</span>`
        : '';
      const dstHint = primaryItem?.onToggleSelect
        ? `<div style="font-size:9.5px;opacity:.58;margin-top:3px">${primaryItem.active ? '点击节点取消延迟图' : '点击节点查看延迟图'}</div>`
        : '';
      const tip = `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;font-weight:600;font-size:12px;margin-bottom:2px">
        <span>${escapeHtml(meta.name)} · ${meta.iata}</span>
        <span style="display:inline-flex;align-items:center;gap:4px">${activeTag}${gatewayBadge}</span>
      </div>${rows.join('') || `<div style="font-size:10.5px;opacity:.65">${comparing ? '未选中' : escapeHtml(effectiveIsp) + '未提供'}</div>`}${gatewayCarryNote}${dstHint}`;

      nextNodes.push({
        id: `dst:${c}`,
        lon: meta.lon,
        lat: meta.lat,
        label: meta.iata,
        labelTone: isGateway ? 'gateway' : 'default',
        gateway: isGateway,
        color: col,
        size: isGateway
          ? isCityFocused || isFocusedGateway
            ? 6.6
            : isDimmed
              ? 4.8
              : 5.8
          : isCityFocused
            ? 5.4
            : isDimmed
              ? 3.4
              : 4.1,
        // 入境第一跳口岸启用轻脉冲呼吸；critical/outage 节点叠加静态红环并复用降速至 0.5Hz 的涟漪（healthy 零新增）
        pulse: !isDimmed && ((isGateway && topTier !== 'unknown') || cityIsCrit),
        pulseHz: cityIsCrit ? 0.5 : undefined,
        statusRingColor: cityRingColor,
        highlighted: isDimmed ? false : isGateway || isCityFocused || cityIsCrit,
        priority: isGateway ? (isCityFocused ? 90 : 84) : isCityFocused ? 76 : 58,
        tooltipHtml: tip,
        data: primaryItem,
      });
    }

    const origins = comparing
      ? comparisonSources
      : hasSrc && source ? [{ host: source, color: undefined }] : [];
    for (const { host, color } of origins) {
      const sameAsChinaCity = destinations.some(c =>
        Math.abs(c.lat - host.lat) < 0.08 && Math.abs(c.lon - host.lon) < 0.08);
      nextNodes.push({
        id: host.id === source?.id ? 'node:src' : `source:${host.id}`, lon: host.lon, lat: host.lat,
        label: host.iata || 'SRC', labelPosition: sameAsChinaCity ? 'left' : 'top', labelTone: 'source',
        color: color || (light ? '#7c3aed' : '#a855f7'), size: 6.2, pulse: true, highlighted: true, priority: 95,
        tooltipHtml: `<b>${comparing ? '分析观测源' : '当前观测源'}</b><div>${escapeHtml(host.name)}</div>`,
      });
    }

    return {
      arcs: nextArcs,
      nodes: nextNodes,
      waypointCount: wpAgg.size,
      tracedCount: traced,
      primaryTierColor: routeTierColor(bestIspTier, light),
      activeAlertCount: curAlerts,
      activeWorstState: worstActive,
    };
  }, [source, displayedRoutes, destinations, selectedRoutes, comparing, comparisonSources, colorBySource, effectiveIsp, focusedCity, isDomesticSource, light, metricLabel, effectiveNowMs]);

  // Co-located machines share a marker; its menu keeps every configured source reachable.
  const { mapNodes, sourcesByNode } = useMemo(() => {
    const byNode = new Map<string, ChinaReturnSource[]>();
    if (!sourceMarkers?.length) return { mapNodes: nodes, sourcesByNode: byNode };
    const groups = new Map<string, ChinaReturnSource[]>();
    for (const host of sourceMarkers) {
      const city = host.iata?.trim().toUpperCase();
      const key = city || `${host.lat.toFixed(2)},${host.lon.toFixed(2)}`;
      const group = groups.get(key);
      if (group) group.push(host);
      else groups.set(key, [host]);
    }
    const markers = [...nodes];
    for (const group of groups.values()) {
      const current = group.find(h => h.id === source?.id);
      const host = current ?? group[0];
      const coincident = nodes.filter(n =>
        (current && n.id === 'node:src') || (Math.abs(n.lat - host.lat) < 0.015 && Math.abs(n.lon - host.lon) < 0.015));
      if (coincident.length) {
        for (const n of coincident) byNode.set(n.id, group);
        continue;
      }
      const id = `source:${host.id}`;
      markers.push({
        id, lat: host.lat, lon: host.lon, label: host.iata || host.name, labelPosition: 'top',
        color: light ? '#6d28d9' : '#c4b5fd', hollow: true, size: 4.5, priority: 70,
        tooltipHtml: group.map(h => escapeHtml(h.name)).join('<br>'),
      });
      byNode.set(id, group);
    }
    return { mapNodes: markers, sourcesByNode: byNode };
  }, [nodes, sourceMarkers, source?.id, light]);

  const [sourceMenu, setSourceMenu] = useState<{
    nodeId: string; pos: GlobeSelectScreenPos; fullscreen: boolean; pinned: boolean;
  } | null>(null);
  const closeTimer = useRef<number | null>(null);
  const cancelMenuClose = useCallback(() => {
    if (closeTimer.current !== null) window.clearTimeout(closeTimer.current);
    closeTimer.current = null;
  }, []);
  const dismissSourceMenu = useCallback(() => {
    cancelMenuClose();
    setSourceMenu(null);
  }, [cancelMenuClose]);
  const leaveSourceMenu = () => {
    if (!sourceMenu || sourceMenu.pinned || closeTimer.current !== null) return;
    closeTimer.current = window.setTimeout(() => {
      closeTimer.current = null;
      setSourceMenu(menu => menu?.pinned ? menu : null);
    }, 220);
  };

  const choicesFor = (node: GlobeNodeItem) => {
    const members = sourcesByNode.get(node.id);
    return onPickSource && members?.length && (members.length > 1 || node.data) ? members : undefined;
  };
  const menuNode = sourceMenu && mapNodes.find(n => n.id === sourceMenu.nodeId);
  const menuMembers = menuNode && choicesFor(menuNode);
  const menuVisible = Boolean(menuMembers && sourceMenu?.fullscreen === fsOpen);
  useEffect(() => {
    if (sourceMenu && !menuVisible) dismissSourceMenu();
  }, [sourceMenu, menuVisible, dismissSourceMenu]);
  useEffect(() => {
    dismissSourceMenu();
    return cancelMenuClose;
  }, [source?.id, fsOpen, dismissSourceMenu, cancelMenuClose]);
  useEffect(() => {
    if (!menuVisible) return;
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      event.preventDefault();
      event.stopPropagation();
      dismissSourceMenu();
    };
    document.addEventListener('keydown', escape, true);
    return () => document.removeEventListener('keydown', escape, true);
  }, [menuVisible, dismissSourceMenu]);
  const holdClock = menuVisible || (pauseOnCanvasHover && wrapHovered && !fsOpen);
  useEffect(() => {
    if (!holdClock) return;
    onCanvasHoverChange?.(true);
    return () => onCanvasHoverChange?.(false);
  }, [holdClock, onCanvasHoverChange]);

  const openSourceMenu = (node: GlobeNodeItem, pos: GlobeSelectScreenPos, pinned: boolean) => {
    cancelMenuClose();
    setSourceMenu(menu => {
      if (menu?.pinned && !pinned) return menu;
      if (menu?.nodeId === node.id && menu.fullscreen === fsOpen) {
        return pinned && !menu.pinned ? { ...menu, pinned: true } : menu;
      }
      return { nodeId: node.id, pos, fullscreen: fsOpen, pinned };
    });
  };
  const hoverSourceNode = (node: GlobeNodeItem | null, pos?: GlobeSelectScreenPos) => {
    if (node && pos && choicesFor(node)) {
      openSourceMenu(node, pos, false);
      return true;
    }
    leaveSourceMenu();
    return false;
  };
  const hasTraceHandler = useMemo(
    () => displayedRoutes.some((r) => Boolean(r.onOpenTrace || r.onToggleSelect)),
    [displayedRoutes]
  );
  const hasNodeSelectHandler = useMemo(
    () => displayedRoutes.some((r) => Boolean(r.onToggleSelect)),
    [displayedRoutes]
  );

  // 点击路径弧线：管理端优先打开 MTR 路由追踪抽屉；游客端无抽屉时直接切选该路径展开延迟图
  const handleSelectArc = useCallback((obj: { data?: unknown }) => {
    dismissSourceMenu();
    const r = obj.data as ChinaReturnRouteItem | undefined;
    if (r?.onOpenTrace) {
      r.onOpenTrace();
    } else if (r?.onToggleSelect) {
      r.onToggleSelect();
    }
  }, [dismissSourceMenu]);

  // 点击节点：切选对应路径并在下方展示延迟图（与在四网矩阵中点击一致）
  const handleSelectNode = useCallback((obj: { data?: unknown }): boolean => {
    const d = obj.data as
      | ChinaReturnRouteItem
      | { kind: 'waypoint'; routes: ChinaReturnRouteItem[] }
      | undefined;
    if (!d) return false;
    if ('kind' in d && d.kind === 'waypoint') {
      const selectable = d.routes.filter((rt) => Boolean(rt.onToggleSelect));
      if (selectable.length === 0) return false;
      const unselected = selectable.filter((rt) => !rt.active);
      const targets = unselected.length > 0 ? unselected : selectable;
      for (const rt of targets) {
        rt.onToggleSelect?.();
      }
      return true;
    }
    const route = d as ChinaReturnRouteItem;
    if (route.onToggleSelect) {
      route.onToggleSelect();
      return true;
    }
    return false;
  }, []);

  const selectMapNode = (node: GlobeNodeItem, pos?: GlobeSelectScreenPos, fullscreen = false) => {
    if (pos && choicesFor(node)) {
      openSourceMenu(node, pos, true);
      return;
    }
    dismissSourceMenu();
    const member = sourcesByNode.get(node.id)?.[0];
    if (member && onPickSource) onPickSource(member.id);
    else if (handleSelectNode(node) && fullscreen) setFsOpen(false);
  };
  const clearMapSelection = () => {
    dismissSourceMenu();
    onClearSource?.();
  };
  const renderSourceMenu = () => {
    if (!menuVisible || !sourceMenu || !menuMembers || !menuNode) return null;
    const { pos, fullscreen } = sourceMenu;
    const topInset = fullscreen ? 0 : viewportInsetTop;
    const boxW = Math.max(1, pos.boxW - (fullscreen ? 0 : viewportInsetRight));
    const boxH = Math.max(1, pos.boxH - topInset - (fullscreen ? 0 : viewportInsetBottom));
    const rows = menuMembers.length + (menuNode.data ? 1 : 0);
    const width = Math.max(1, Math.min(208, boxW - 8));
    const height = Math.max(1, Math.min(176, rows * 32 + 14, boxH - 8));
    const { left, top } = placeGlobeFloatingBox(pos.x, pos.y - topInset, boxW, boxH, width, height, null,
      { pad: 4, gapX: 0, gapY: 0 });
    return (
      <div role="group" aria-label="选择四网观测源"
        className="absolute z-30 overflow-auto hm-card p-1.5 text-xs"
        style={{ left, top: top + topInset, width, maxHeight: height }}
        onPointerEnter={cancelMenuClose} onPointerLeave={leaveSourceMenu}
        onFocusCapture={() => openSourceMenu(menuNode, pos, true)}>
        {menuMembers.map(h => <button key={h.id} type="button" aria-pressed={h.id === source?.id}
          className="block w-full rounded-lg px-2.5 py-2 text-left hover:bg-[var(--hm-surface-2)]"
          onClick={() => { dismissSourceMenu(); onPickSource?.(h.id); }}>{h.name}</button>)}
        {Boolean(menuNode.data) && <button type="button" className="block w-full px-2.5 py-2 text-left"
          onClick={() => { dismissSourceMenu(); if (handleSelectNode(menuNode) && fullscreen) setFsOpen(false); }}>查看线路</button>}
      </div>
    );
  };
  const sourcePanel = renderSourceMenu();
  const canSelectNode = hasNodeSelectHandler || Boolean(onPickSource && sourcesByNode.size);
  const activeAlertColor =
    activeAlertCount > 0 ? healthStateColor(activeWorstState, light) : undefined;
  const activeRingColor =
    isAlertState(activeWorstState) ? healthStateColor(activeWorstState, light) : undefined;
  const isRecoveringOnly =
    activeAlertCount === 0 && activeWorstState === 'recovering';
  const isElevatedOnly =
    activeAlertCount === 0 && activeWorstState === 'elevated';

  const statusIsps = comparing ? [...new Set(selectedRoutes.map(r => r.isp))] : [effectiveIsp];
  const statusOverlay = (
    <div
      className="pointer-events-none absolute top-2.5 left-3 z-10 inline-flex h-[26px] items-center gap-1.5 px-2.5 rounded-full border border-[var(--hm-border)] bg-white/82 dark:bg-[#0b1220]/78 backdrop-blur-xl text-[var(--hm-text)] shadow-[0_4px_14px_-4px_rgba(15,23,42,0.16)] dark:shadow-[0_6px_18px_-4px_rgba(0,0,0,0.52)] transition-all duration-300 ease-out"
      style={{
        ...(controlsTopOffset !== undefined ? { top: controlsTopOffset } : {}),
        ...(activeAlertColor && isSevereState(activeWorstState)
          ? { borderColor: `${activeAlertColor}55` }
          : {}),
      }}
    >
      <span
        className="relative size-2 rounded-full shrink-0"
        style={{ backgroundColor: primaryTierColor }}
      >
        {activeRingColor && (
          <span
            className="absolute -inset-[2px] rounded-full border-[1.25px]"
            style={{ borderColor: activeRingColor }}
          />
        )}
      </span>
      <span className="inline-flex items-baseline gap-1.5 leading-none whitespace-nowrap">
        <span className="text-[11.5px] font-semibold tracking-tight leading-none">
          {statusIsps.join(' / ') || '已选线路'}
        </span>
        <span className="text-[10.5px] font-mono font-medium leading-none text-[var(--hm-muted)] tabular-nums">
          {statusIsps.length === 1 ? ISP_ASN_MAP[statusIsps[0]] : null}
        </span>
      </span>
      {activeAlertCount > 0 && activeAlertColor ? (
        <>
          <span className="opacity-30 leading-none">·</span>
          <span
            className="inline-flex items-center gap-1 text-[10px] font-medium leading-none whitespace-nowrap tabular-nums"
            style={{ color: activeAlertColor }}
          >
            <span
              className="size-1.5 rounded-full shrink-0"
              style={{ backgroundColor: activeAlertColor }}
            />
            <span>{activeAlertCount} 条异常</span>
          </span>
        </>
      ) : isElevatedOnly ? (
        <>
          <span className="opacity-30 leading-none">·</span>
          <span
            className="inline-flex items-center gap-1 text-[10px] font-medium leading-none whitespace-nowrap"
            style={{ color: healthStateColor('elevated', light) }}
          >
            <span
              className="size-1.5 rounded-full shrink-0"
              style={{ backgroundColor: healthStateColor('elevated', light) }}
            />
            <span>延迟升高</span>
          </span>
        </>
      ) : isRecoveringOnly ? (
        <>
          <span className="opacity-30 leading-none">·</span>
          <span
            className="inline-flex items-center gap-1 text-[10px] font-medium leading-none whitespace-nowrap"
            style={{ color: healthStateColor('recovering', light) }}
          >
            <span
              className="size-1.5 rounded-full shrink-0"
              style={{ backgroundColor: healthStateColor('recovering', light) }}
            />
            <span>恢复中</span>
          </span>
        </>
      ) : null}
      {tracedCount === 0 && !loading && familyRoutes.length > 0 && (
        <>
          <span className="opacity-30 leading-none">·</span>
          <span className="text-[10px] leading-none text-[var(--hm-muted)] whitespace-nowrap">参考直连</span>
        </>
      )}
    </div>
  );

  const legendOverlay = (
    <div
      style={
        legendBottomOffset !== undefined || hideLegend
          ? {
              bottom: legendBottomOffset ?? 10,
              opacity: hideLegend ? 0 : 1,
              transform: hideLegend ? 'translate3d(0, 6px, 0)' : 'translate3d(0, 0, 0)',
              transition:
                'bottom 300ms cubic-bezier(0.22, 1, 0.36, 1), opacity 200ms ease, transform 220ms ease',
            }
          : undefined
      }
      className="pointer-events-none absolute bottom-2.5 left-3 z-10 flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1 rounded-full text-[10.5px] font-mono border border-[var(--hm-border)] bg-white/82 dark:bg-[#0b1220]/78 backdrop-blur-xl text-[var(--hm-text-secondary)] shadow-[0_4px_14px_-4px_rgba(15,23,42,0.14)] dark:shadow-[0_6px_18px_-4px_rgba(0,0,0,0.48)]"
    >
      {(colorBySource ? comparisonSources.map(({ host, color }) => ({ key: host.id, label: host.iata || host.name, color })) : [
        { key: 'premium', label: 'Premium', color: routeTierColor('premium', light) },
        { key: 'direct', label: 'Direct', color: routeTierColor('direct', light) },
        { key: 'transit', label: 'Tier-1', color: routeTierColor('transit', light) },
      ]).map(({ key, label, color }) => (
        <span key={key} className="inline-flex items-center gap-1.5 whitespace-nowrap">
          <span className="inline-block w-3 h-[2.5px] rounded-full" style={{ backgroundColor: color }} />
          <span>{label}</span>
        </span>
      ))}
      <span className="h-2.5 w-px bg-[var(--hm-border-strong)]" aria-hidden="true" />
      {!isDomesticSource && (
        <span className="inline-flex items-center gap-1 whitespace-nowrap font-sans">
          <span
            className="inline-flex items-center justify-center size-[11px] rounded-full border-[1.5px] bg-white dark:bg-[#0f172a]"
            style={{ borderColor: primaryTierColor }}
          >
            <span
              className="size-[5px] rounded-full"
              style={{ backgroundColor: primaryTierColor }}
            />
          </span>
          <span>入口</span>
        </span>
      )}
      <span className="inline-flex items-center gap-1 whitespace-nowrap font-sans">
        <span
          className="inline-block size-[6px] rounded-full"
          style={{ backgroundColor: light ? '#64748b' : '#94a3b8' }}
        />
        <span>终点</span>
      </span>
      <span className="inline-flex items-center gap-1 whitespace-nowrap font-sans">
        <span
          className="inline-block size-[7px] rounded-full border-[1.5px] bg-white dark:bg-[#0d1526]"
          style={{ borderColor: light ? '#475569' : '#cbd5e1' }}
        />
        <span>途经{waypointCount > 0 ? `(${waypointCount})` : ''}</span>
      </span>
    </div>
  );

  return (
    <>
      <div
        ref={globeWrapRef}
        onMouseEnter={() => setWrapHovered(true)}
        onMouseLeave={() => setWrapHovered(false)}
        className={
          immersive
            ? `relative h-full w-full overflow-hidden min-w-0 ${className}`
            : `hm-card !rounded-[20px] overflow-hidden min-w-0 ${className}`
        }
      >
        <Globe3DCanvas
          arcs={arcs}
          nodes={mapNodes}
          cameraTarget={cameraTarget}
          cameraResetKey={resetKey}
          flightArriveTarget={
            !comparing && source && (source.lat !== 0 || source.lon !== 0)
              ? { lon: source.lon, lat: source.lat }
              : undefined
          }
          height={inlineHeight}
          viewportInsetRight={viewportInsetRight}
          viewportInsetTop={viewportInsetTop}
          viewportInsetBottom={viewportInsetBottom}
          controlsTopOffset={controlsTopOffset}
          light={light}
          interactive
          showAutoRotateToggle={false}
          autoTour={false}
          fullBleed
          paused={fsOpen}
          loading={loading}
          loadingLabel="正在加载回国路由..."
          onSelectArc={hasTraceHandler || onClearSource ? handleSelectArc : undefined}
          onSelectNode={canSelectNode ? selectMapNode : undefined}
          onClickEmpty={onClearSource ? clearMapSelection : undefined}
          onHoverNode={!fsOpen && onPickSource ? hoverSourceNode : undefined}
          suppressTooltip={!fsOpen && menuVisible}
          overlay={
            <>
              {statusOverlay}
              {!fsOpen && sourcePanel}
              {legendOverlay}
            </>
          }
          extraTopRight={globeWindow ? undefined :
            <GlassButton
              size="sm"
              icon={<Maximize2 />}
              onClick={() => setFsOpen(true)}
              className="w-8 !px-0"
              title="全屏查看回国路由 3D 地球"
              aria-label="全屏查看回国路由 3D 地球"
            />
          }
        />
      </div>

      {/* 全屏沉浸式 3D 回国路由地球（仅四家运营商，无「全部」） */}
      <ChartFullscreenModal
        open={fsOpen}
        onClose={() => setFsOpen(false)}
        title={`回国真实路由拓扑 · ${source?.name || ''} (${family.toUpperCase()} · ${effectiveIsp})`}
      >
        <div className="flex-1 min-h-0 w-full flex flex-col gap-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2 px-1">
            <div className="inline-flex items-center p-0.5 rounded-full bg-black/[0.045] dark:bg-white/[0.08] border border-[var(--hm-border)]">
              {CHINA_RETURN_ISPS.filter((i) => availableIsps.includes(i.name)).map((isp) => {
                const st = ispWorstHealthMap[isp.name];
                const showDot = isAlertState(st) || st === 'recovering';
                return (
                  <button
                    key={isp.name}
                    type="button"
                    onClick={() => handlePickIsp(isp.name)}
                    className={`h-7 px-3 rounded-full text-xs font-medium transition-colors cursor-pointer inline-flex items-center gap-1.5 ${
                      effectiveIsp === isp.name
                        ? 'bg-white dark:bg-[#1f293d] text-hm-accent shadow-xs font-semibold'
                        : 'text-[var(--hm-muted)] hover:text-[var(--hm-text)]'
                    }`}
                  >
                    <span>{isp.name}</span>
                    {showDot && (
                      <span
                        className="size-1.5 rounded-full shrink-0"
                        style={{ backgroundColor: healthStateColor(st, light) }}
                      />
                    )}
                  </button>
                );
              })}
            </div>
            {availableIsps.length > 1 && (
              <GlassButton
                size="sm"
                icon={resolvedAutoCycle ? <Pause /> : <Play />}
                iconPosition="start"
                onClick={handleToggleCycle}
              >
                {resolvedAutoCycle ? '暂停轮换' : '自动轮换'}
              </GlassButton>
            )}
          </div>
          <div className="flex-1 min-h-0 rounded-[16px] overflow-hidden border border-[var(--hm-border)] flex flex-col">
            <Globe3DCanvas
              arcs={arcs}
              nodes={mapNodes}
              cameraTarget={fsCameraTarget}
              cameraResetKey={`${resetKey}|fs`}
              flightArriveTarget={
                !comparing && source && (source.lat !== 0 || source.lon !== 0)
                  ? { lon: source.lon, lat: source.lat }
                  : undefined
              }
              height="100%"
              light={light}
              interactive
              showAutoRotateToggle={false}
              autoTour={false}
              fullBleed
              loading={loading}
              onSelectArc={
                hasTraceHandler || onClearSource
                  ? (arc) => {
                      dismissSourceMenu();
                      const r = arc.data as ChinaReturnRouteItem | undefined;
                      if (r?.onOpenTrace) {
                        setFsOpen(false);
                        r.onOpenTrace();
                      }
                    }
                  : undefined
              }
              onSelectNode={canSelectNode ? (node, pos) => selectMapNode(node, pos, true) : undefined}
              onClickEmpty={onClearSource ? clearMapSelection : undefined}
              onHoverNode={onPickSource ? hoverSourceNode : undefined}
              suppressTooltip={menuVisible}
              overlay={
                <>
                  {statusOverlay}
                  {sourcePanel}
                  {legendOverlay}
                </>
              }
            />
          </div>
        </div>
      </ChartFullscreenModal>
    </>
  );
});
