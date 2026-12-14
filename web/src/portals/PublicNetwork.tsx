import { useNetworkSeries, type PublicSeriesTarget } from '../hooks/useNetworkSeries';
import { useChinaRouteSelection } from '../hooks/useChinaRouteSelection';
import { publicChinaIsps, publicChinaLine, publicChinaTargets, type PublicChinaCell } from '../utils/chinaPublicTargets';
import { ObservationBar } from '../components/network/ObservationBar';
import { Switch } from '../components/ui/GlassControls';
import { recordedFamilies } from '../utils/networkObservation';
import type { GlobalTraceFamily } from '../utils/networkGlobalTrace';
import { disableUnavailablePublicTrace, makePublicPinKey, publicTraceLinks, publicHistoryIndex, publicObservationTargets, publicRouteKey } from '../utils/networkPublicTraces';
import { LinkDetailTabs } from '../components/network/LinkDetailTabs';
import { ChinaLinkPanel } from '../components/network/ChinaLinkPanel';
import { chinaTraceFamilies, type ChinaTraceTarget, type TraceCursor } from '../utils/networkTraceHistory';
import type { ChinaRouteRecord } from '../utils/chinaRouteSelection';
import { GlobePlaybackButton } from '../components/GlobePlaybackButton';
import { GlobalMapToolbar, GlobeToolbar } from '../components/GlobeToolbar';
import { GlobalGlobeStage } from '../components/GlobalGlobeStage';
import { GroupedSourceDock, NetworkSourcePill } from '../components/GroupedSourceDock';
import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import {
  Activity, Globe, Grid3X3,
  Pin, Table2, X
} from 'lucide-react';
import {
  GlassButton,
} from '@/components/ui/GlassPrimitives';
import {
  apiFetch, fmtLatency, isProbeTimeout, latencyColor,
} from '../api';
import type {
  BackboneTopologyData,
  GeoHostTelemetry,
  GeoNodePoint,
  WorldGeoSourcePickerConfig,
} from '../components/WorldGeoMap';
import type { ChinaReturnISP, ChinaReturnRouteItem, ChinaReturnSource } from '../components/ChinaReturnGlobe';
import type { SmokePingLineItem } from '../components/SmokePingChart';
import {
  ChinaISPStage,
  type ChinaISPStageTrendPanelContext,
  type ChinaISPStageGlobeLayout,
  type ChinaISPStageTrendPanelProp,
} from '../components/ChinaISPStage';
import { buildPublicGlobalTargetKey, buildCrossSourceMeta, formatChartLineTitle } from '../utils/networkLabels';
import {
  groupNodesByContinent, hasGlobeCoordinates,
  pickDefaultSource,
} from '../utils/continents';
import type { GlobeRegionKey } from '../utils/globeMath';
import { ChinaISPMatrix, ChinaISPMatrixCell, type ChinaISPMatrixHoverPos } from '../components/ChinaISPMatrix';
import { ChinaIspControlStrip } from '../components/ChinaIspControlStrip';
import {
  LinkHealthBanner,
  type LinkHealthGroupMemberMeta,
} from '../components/LinkHealthBanner';
import {
  CHINA_RETURN_ISPS,
  isChinaMainlandGatewaySource,
  isChinaReturnIspName,
  resolveChinaRouteFromLine,
} from '../utils/chinaEntry';
import { useIspRotationClock } from '../hooks/useIspRotationClock';
import {
  effectiveAlertState,
  healthStateMeta,
  isAlertState,
  normalizeHealthState,
  pickWorstHealthState,
  type HealthGroupItem,
  type LinkHealthState,
} from '../utils/linkHealth';
import { RetryableLazy } from '../components/ErrorBoundary';
import { SegmentedControl } from '../components/SegmentedControl';
import { StatusPill } from '../components/ui/GlassSurface';
import {
  ChartLoadingSkeleton,
  ChinaMatrixSkeleton,
  GlobeLoadingPlaceholder,
  LoadingPill,
  Skeleton,
  TopLoadingBar,
} from '../components/ui/LoadingState';
import { useVisibilityRefresh } from '../hooks/useVisibilityRefresh';

const loadWorldGeoMap = () => import('../components/WorldGeoMap').then((m) => ({ default: m.WorldGeoMap }));
const loadChinaReturnGlobe = () =>
  import('../components/ChinaReturnGlobe').then((m) => ({ default: m.ChinaReturnGlobe }));
const loadSmokePingChart = () => import('../components/SmokePingChart').then((m) => ({ default: m.SmokePingChart }));
const loadChinaISPOverlayChart = () =>
  import('../components/ChinaISPOverlayChart').then((m) => ({ default: m.ChinaISPOverlayChart }));
const loadPublicGlobalTLSChart = () =>
  import('../components/PublicGlobalTLSChart').then((m) => ({ default: m.PublicGlobalTLSChart }));
const loadRouteHistoryPanel = () =>
  import('../components/network/RouteHistoryPanel').then(m => ({ default: m.RouteHistoryPanel }));

import { PublicHostList, publicHostRow } from './PublicHostList';
import type { OverviewInput, PublicOverview } from './PublicPortal';

type PublicGlobalViewMode = 'globe' | 'list';

type PublicSelectedLine = ReturnType<typeof publicChinaLine>;

interface PublicPinnedLine extends PublicSelectedLine {
  pinKey: string;
  source_public_id: string;
  source_alias: string;
  source_iata?: string;
  route_path?: string;
  route_label?: string;
  route_tier?: string;
  route_detail?: string;
}

function hasCurrentPublicChinaTargets(source: any): boolean {
  if (source.allow_china_isp !== true || source.has_china_isp === false) return false;
  // 摘要只有标记，完整快照还需要核对实际可展示的目标。
  return Array.isArray(source.china_isp)
    ? publicChinaTargets(source.china_isp).length > 0 : source.has_china_isp === true;
}

interface PublicChinaIspSectionProps {
  isMobile: boolean;
  rotationEnabled: boolean;
  selectedSourcePubId: string;
  chinaProto: 'tcp' | 'icmp';
  effectiveChinaFamily: 'ipv4' | 'ipv6';
  onSwitchFamily: (next: 'ipv4' | 'ipv6') => void;
  publicChinaFamilyStats: { v4Total: number; v6Total: number; v4Selected: number; v6Selected: number };
  availablePublicChinaIsps: ChinaReturnISP[];
  publicIspHealthMap: Partial<Record<ChinaReturnISP, LinkHealthState>>;
  activeChinaCells: PublicChinaCell[];
  traceActions: ReadonlyMap<string, () => void>;
  routeRecords: Map<string, ChinaRouteRecord>;
  analysisRoutes: ChinaReturnRouteItem[] | null;
  activeNet: any;
  selectedLines: PublicSelectedLine[];
  pinnedLines: PublicPinnedLine[];
  metricStat: 'p50' | 'p95' | 'max';
  metricLabel: 'P50' | 'P95' | 'MAX';
  chinaGlobeSource: any;
  sourceMarkers: ChinaReturnSource[];
  onPickSource: (id: string) => void;
  onClearSource: () => void;
  tourRequest: number;
  netLoading: boolean;
  onToggleChinaCell: (cell: PublicChinaCell) => void;
  onClearSelectedLines: () => void;
  onCompareGroup: (members: string[], group: HealthGroupItem) => void;
  /** 是否展示网络状态告警（受后台 show_network_alerts 开关控制） */
  showNetworkAlerts: boolean;
  /** 未手动选中节点且存在多个中国四网源时：播完当前节点末项运营商后切至下一个源节点 */
  onAdvanceSourceCycle?: () => void;
  /** 是否启用跨源顺序轮播（未手动锁定源节点且无正在对比的曲线） */
  allowSourceCycle?: boolean;
  /** 桌面全幅悬浮舞台：顶部控制条右侧元信息/统计口径插槽 */
  desktopTopRightSlot?: React.ReactNode;
  /** 桌面全幅悬浮舞台：紧贴控制条下方的轻盈悬浮节点切换带 */
  desktopSourceDock?: React.ReactNode;
  /** 是否存在待展示的延迟趋势面板 */
  splitActive?: boolean;
  /** 趋势面板展开时建议同步聚焦的运营商（伴随自动暂停轮播；用户仍可手动重新开启） */
  preferredFocusIsp?: ChinaReturnISP | null;
  tracingIsp?: ChinaReturnISP;
  /** 鼠标悬停延迟趋势图表时透传的高亮路径 */
  externalHoveredRoute?: ChinaISPMatrixHoverPos | null;
  /** 宽屏右侧滑入的完整延迟趋势面板 */
  splitTrendPanel?: ChinaISPStageTrendPanelProp;
  /** 非宽屏/移动端降级展示在舞台下方的延迟趋势面板 */
  belowTrendPanel?: React.ReactNode;
}

/** 隔离中国四网 4.2s 轮换时钟与矩阵/地球悬停态，避免触发 PublicPortal 根组件全页 diff */
const PublicChinaIspSection: React.FC<PublicChinaIspSectionProps> = React.memo(({
  isMobile,
  rotationEnabled,
  selectedSourcePubId,
  chinaProto,
  effectiveChinaFamily,
  onSwitchFamily,
  publicChinaFamilyStats,
  availablePublicChinaIsps,
  publicIspHealthMap,
  activeChinaCells, traceActions, routeRecords, analysisRoutes,
  activeNet,
  selectedLines,
  pinnedLines,
  metricStat,
  metricLabel,
  chinaGlobeSource,
  sourceMarkers, onPickSource, onClearSource, tourRequest,
  netLoading,
  onToggleChinaCell,
  onClearSelectedLines,
  onCompareGroup,
  showNetworkAlerts,
  onAdvanceSourceCycle,
  allowSourceCycle = false,
  desktopTopRightSlot,
  desktopSourceDock,
  splitActive = false,
  preferredFocusIsp = null,
  tracingIsp,
  externalHoveredRoute = null,
  splitTrendPanel,
  belowTrendPanel,
}) => {
  const [matrixExpanded, setMatrixExpanded] = useState(false);
  const [chinaActiveIsp, setChinaActiveIsp] = useState<ChinaReturnISP>('电信');
  const [chinaAutoCycle, setChinaAutoCycle] = useState<boolean>(() => {
    if (typeof window === 'undefined') return true;
    return !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
  });
  const [chinaGlobeHovered, setChinaGlobeHovered] = useState<boolean>(false);
  const [chinaHoveredCell, setChinaHoveredCell] = useState<ChinaISPMatrixHoverPos | null>(null);

  // 只要四网延迟趋势图进入展示态，自动暂停自动播放并聚焦当前最新同源线路运营商（用户仍可随时点击播放开启）
  const prevSplitActiveRef = useRef<boolean>(false);
  useEffect(() => {
    const wasActive = prevSplitActiveRef.current;
    prevSplitActiveRef.current = splitActive;
    if (splitActive && !wasActive) {
      setChinaAutoCycle(false);
      if (preferredFocusIsp && availablePublicChinaIsps.includes(preferredFocusIsp)) {
        setChinaActiveIsp(preferredFocusIsp);
      }
    }
  }, [splitActive, preferredFocusIsp, availablePublicChinaIsps]);

  const rotationIsps = useMemo(() => allowSourceCycle
    ? availablePublicChinaIsps.filter(isp => isp !== '教育网')
    : availablePublicChinaIsps, [allowSourceCycle, availablePublicChinaIsps]);
  const playingTour = allowSourceCycle && chinaAutoCycle;
  const displayIsps = playingTour ? rotationIsps : availablePublicChinaIsps;
  const effectivePublicChinaIsp = displayIsps.includes(chinaActiveIsp) ? chinaActiveIsp :
    (displayIsps[0] ?? availablePublicChinaIsps[0] ?? '电信');
  useEffect(() => { setChinaActiveIsp('电信'); }, [selectedSourcePubId]);
  useEffect(() => {
    if (!tracingIsp) return;
    setChinaAutoCycle(false);
    setChinaActiveIsp(tracingIsp);
    setChinaHoveredCell(null);
  }, [tracingIsp, effectiveChinaFamily, selectedSourcePubId]);
  useEffect(() => {
    if (!tourRequest) return;
    setChinaActiveIsp('电信');
    setChinaAutoCycle(true);
    setChinaHoveredCell(null);
    setChinaGlobeHovered(false);
  }, [tourRequest]);

  useEffect(() => {
    if (!playingTour || !rotationEnabled || rotationIsps.length) return;
    if (onAdvanceSourceCycle) onAdvanceSourceCycle();
    else {
      setChinaAutoCycle(false);
      onPickSource(selectedSourcePubId);
    }
  }, [playingTour, rotationEnabled, rotationIsps.length, onAdvanceSourceCycle, onPickSource, selectedSourcePubId]);

  const publicChinaRotationClock = useIspRotationClock<ChinaReturnISP>({
    items: rotationIsps,
    activeItem: effectivePublicChinaIsp,
    onAdvance: setChinaActiveIsp,
    onCycleComplete: allowSourceCycle ? onAdvanceSourceCycle : undefined,
    allowSingleItemCycle: allowSourceCycle && Boolean(onAdvanceSourceCycle),
    enabled: rotationEnabled && chinaAutoCycle,
    hovered: Boolean(chinaHoveredCell || externalHoveredRoute || chinaGlobeHovered),
    itemHealthMap: showNetworkAlerts ? publicIspHealthMap : undefined,
    resetKey: `${selectedSourcePubId}|${chinaProto}|${effectiveChinaFamily}|${tourRequest}`,
  });

  useEffect(() => {
    setChinaHoveredCell(null);
  }, [selectedSourcePubId, chinaProto, effectiveChinaFamily]);

  const handleManualPickPublicIsp = useCallback((isp: ChinaReturnISP) => {
    setChinaActiveIsp(isp);
    setChinaAutoCycle(false);
    setChinaHoveredCell((prev) => (prev && prev.isp !== isp ? null : prev));
  }, []);

  const handleTogglePublicAutoCycle = useCallback(() => {
    setChinaAutoCycle((prev) => !prev);
  }, []);

  const handleSwitchFamily = useCallback(
    (next: 'ipv4' | 'ipv6') => {
      setChinaHoveredCell(null);
      onSwitchFamily(next);
    },
    [onSwitchFamily]
  );

  const handleFocusGroup = useCallback((group: HealthGroupItem, primaryIsp?: string) => {
    const candidate =
      (isChinaReturnIspName(primaryIsp) && primaryIsp) ||
      (group.isps || []).find((isp): isp is ChinaReturnISP => isChinaReturnIspName(isp)) ||
      (group.scope === 'isp' && isChinaReturnIspName(group.key) ? group.key : undefined);
    if (candidate) {
      setChinaActiveIsp(candidate);
      setChinaAutoCycle(false);
    }
  }, []);

  const curSrcPubId = activeNet?.source_public_id || '';
  const prevAnimSrcRef = useRef<string>(curSrcPubId);
  const [matrixFadeParity, setMatrixFadeParity] = useState<0 | 1 | 2>(0);
  useEffect(() => {
    if (prevAnimSrcRef.current && curSrcPubId && prevAnimSrcRef.current !== curSrcPubId) {
      setMatrixFadeParity((p) => (p === 1 ? 2 : 1));
    }
    prevAnimSrcRef.current = curSrcPubId;
  }, [curSrcPubId]);
  const matrixFadeClass =
    matrixFadeParity === 1
      ? 'hm-china-src-fade-a'
      : matrixFadeParity === 2
        ? 'hm-china-src-fade-b'
        : '';

  const publicMatrixCells = useMemo<ChinaISPMatrixCell[]>(() => {
    const selKeySet = new Set(selectedLines.map((s) => s.key));
    const pinKeySet = new Set(pinnedLines.map((p) => p.pinKey));
    return activeChinaCells.map((cell) => {
      const k = cell.key;
      const pk = makePublicPinKey(curSrcPubId, k);
      return {
        family: cell.family,
        iata: cell.iata,
        isp: cell.isp,
        active: selKeySet.has(k) || pinKeySet.has(pk),
        protocol: cell.protocol,
        port: cell.port,
        sampleCount: cell.sample_count,
        status: cell.status,
        p50Ms: cell.p50_ms > 0 ? cell.p50_ms : cell.mean_ms,
        meanMs: cell.mean_ms,
        p95Ms: cell.p95_ms,
        maxMs: cell.max_ms,
        lossPct: cell.loss_pct,
        waypoints: cell.route_waypoints,
        trace: cell.route_label
          ? {
              hasRecord: true,
              success: true,
              routeLabel: cell.route_label,
              routeDetail: cell.route_detail,
              routeTier: cell.route_tier,
              hopCount: cell.hop_count,
            }
          : undefined,
        live: cell.live,
        health: showNetworkAlerts ? cell.health : undefined,
        onToggleSelect: () => onToggleChinaCell(cell),
        onOpenTrace: traceActions.get(pk),
      };
    });
  }, [activeChinaCells, selectedLines, pinnedLines, curSrcPubId, onToggleChinaCell, showNetworkAlerts, traceActions]);

  const publicGlobeRoutes = useMemo<ChinaReturnRouteItem[]>(() => {
    const selected = new Set(selectedLines.map(line => line.key));
    const pinned = new Set(pinnedLines.map(line => line.pinKey));
    return activeChinaCells.flatMap(cell => {
      const k = cell.key;
      const key = makePublicPinKey(curSrcPubId, k);
      const record = routeRecords.get(key);
      return record ? [{ ...record, active: selected.has(k) || pinned.has(key),
        onToggleSelect: () => onToggleChinaCell(cell), onOpenTrace: traceActions.get(key) }] : [];
    });
  }, [activeChinaCells, selectedLines, pinnedLines, curSrcPubId, routeRecords, onToggleChinaCell, traceActions]);

  const { publicChinaMemberMetaMap, publicChinaHealthGroups } = useMemo(() => {
    const memberMeta: Record<string, LinkHealthGroupMemberMeta> = {};
    const famIdSet = new Set<string>();
    for (const cell of activeChinaCells) {
      const fam = cell.family;
      const pid = String(cell.public_target_id || '').trim();
      if (fam !== effectiveChinaFamily || !pid) continue;
      famIdSet.add(pid);
      memberMeta[pid] = {
        isp: cell.isp,
        iata: cell.iata,
        liveP50Ms: cell.live && cell.live.p50_ms > 0 ? cell.live.p50_ms : undefined,
        baselineP50Ms: cell.health?.baseline_p50_ms && cell.health.baseline_p50_ms > 0 ? cell.health.baseline_p50_ms : undefined,
      };
    }
    const rawHealthGroups: HealthGroupItem[] = Array.isArray(activeNet?.health_groups)
      ? activeNet.health_groups
      : [];
    const groups = rawHealthGroups.filter((g) => {
      if (!g) return false;
      if (g.scope === 'route' || g.scope === 'isp') return true;
      if (g.scope === 'source' || g.scope === 'target') {
        return Array.isArray(g.members) && g.members.some((id) => famIdSet.has(id));
      }
      return false;
    });
    return { publicChinaMemberMetaMap: memberMeta, publicChinaHealthGroups: groups };
  }, [activeChinaCells, effectiveChinaFamily, activeNet?.health_groups]);

  const publicSelectedChinaIds = useMemo(() => {
    const set = new Set<string>();
    for (const s of selectedLines) {
      if (
        (s.family === 'ipv6' ? 'ipv6' : 'ipv4') === effectiveChinaFamily &&
        String(s.protocol || 'tcp').toLowerCase() === chinaProto
      ) {
        set.add(s.public_target_id);
      }
    }
    for (const p of pinnedLines) {
      if (
        p.source_public_id === curSrcPubId &&
        (p.family === 'ipv6' ? 'ipv6' : 'ipv4') === effectiveChinaFamily &&
        String(p.protocol || 'tcp').toLowerCase() === chinaProto
      ) {
        set.add(p.public_target_id);
      }
    }
    return set;
  }, [selectedLines, pinnedLines, curSrcPubId, effectiveChinaFamily, chinaProto]);

  const domesticSource = useMemo(() => isChinaMainlandGatewaySource(chinaGlobeSource), [chinaGlobeSource]);

  const activeHoveredCell = chinaHoveredCell ?? externalHoveredRoute;
  const hoveredRoute = useMemo(
    () =>
      activeHoveredCell && activeHoveredCell.family === effectiveChinaFamily
        ? { iata: activeHoveredCell.iata, isp: activeHoveredCell.isp }
        : null,
    [activeHoveredCell, effectiveChinaFamily]
  );

  const globeProps = useMemo(
    () => ({
      source: chinaGlobeSource,
      sourceMarkers, onPickSource, onClearSource,
      family: effectiveChinaFamily,
      metricLabel,
      routes: publicGlobeRoutes,
      analysisRoutes,
      activeIsp: effectivePublicChinaIsp,
      onSelectIsp: handleManualPickPublicIsp,
      autoCycle: chinaAutoCycle,
      onToggleAutoCycle: handleTogglePublicAutoCycle,
      pauseOnCanvasHover: !allowSourceCycle,
      onCanvasHoverChange: setChinaGlobeHovered,
      hoveredRoute,
      loading: netLoading,
    }),
    [
      chinaGlobeSource, sourceMarkers, onPickSource, onClearSource, allowSourceCycle,
      effectiveChinaFamily,
      metricLabel,
      publicGlobeRoutes, analysisRoutes,
      effectivePublicChinaIsp,
      handleManualPickPublicIsp,
      chinaAutoCycle,
      handleTogglePublicAutoCycle,
      hoveredRoute,
      netLoading,
    ]
  );

  const topBanner = useMemo(
    () =>
      showNetworkAlerts ? (
        <LinkHealthBanner
          variant="embedded"
          compact={isMobile}
          groups={publicChinaHealthGroups}
          memberMetaMap={publicChinaMemberMetaMap}
          family={effectiveChinaFamily}
          protocol={chinaProto}
          selectedMembers={publicSelectedChinaIds}
          onFocusGroup={handleFocusGroup}
          onCompareGroup={onCompareGroup}
        />
      ) : undefined,
    [
      showNetworkAlerts,
      isMobile,
      publicChinaHealthGroups,
      publicChinaMemberMetaMap,
      effectiveChinaFamily,
      chinaProto,
      publicSelectedChinaIds,
      handleFocusGroup,
      onCompareGroup,
    ]
  );

  const otherFam: 'ipv4' | 'ipv6' = effectiveChinaFamily === 'ipv4' ? 'ipv6' : 'ipv4';
  const otherSel = otherFam === 'ipv6' ? publicChinaFamilyStats.v6Selected : publicChinaFamilyStats.v4Selected;
  const otherHas = otherFam === 'ipv6' ? publicChinaFamilyStats.v6Total > 0 : publicChinaFamilyStats.v4Total > 0;

  // 桌面端：沉浸式全幅悬浮舞台（上方控制与节点选择悬浮、下方运营商矩阵悬浮；宽屏选中链路时地图动画缩放移至左侧、右侧展开延迟趋势）
  return (
      <ChinaISPStage
        splitActive={splitActive}
        matrixExpanded={matrixExpanded}
        bottomFadeClassName={matrixFadeClass}
        topOverlay={
          <GlobeToolbar
            source={desktopSourceDock}
            family={
              <SegmentedControl
                size="xs"
                mono
                value={effectiveChinaFamily}
                onChange={(v) => handleSwitchFamily(v as 'ipv4' | 'ipv6')}
                aria-label="切换 IPv4 或 IPv6 回国路由与四网矩阵"
                options={[
                  {
                    value: 'ipv4',
                    label: 'IPv4',
                    badge: publicChinaFamilyStats.v4Selected || undefined,
                    disabled: publicChinaFamilyStats.v4Total === 0 && publicChinaFamilyStats.v6Total > 0,
                  },
                  {
                    value: 'ipv6',
                    label: 'IPv6',
                    badge: publicChinaFamilyStats.v6Selected || undefined,
                    disabled: publicChinaFamilyStats.v6Total === 0 && publicChinaFamilyStats.v4Total > 0,
                  },
                ]}
              />
            }
            navigation={
              <ChinaIspControlStrip
                compact={isMobile}
                activeIsp={activeHoveredCell?.isp ?? effectivePublicChinaIsp}
                availableIsps={availablePublicChinaIsps}
                onSelectIsp={handleManualPickPublicIsp}
                autoCycle={chinaAutoCycle}
                onToggleAutoCycle={handleTogglePublicAutoCycle}
                paused={Boolean(activeHoveredCell || chinaGlobeHovered)}
                rotationClock={publicChinaRotationClock}
                ispHealthMap={showNetworkAlerts ? publicIspHealthMap : undefined}
              />
            }
            selection={<>
              {otherSel > 0 && otherHas && (
                <button
                  type="button"
                  onClick={() => handleSwitchFamily(otherFam)}
                  className="inline-flex items-center gap-1 px-2.5 py-0.5 rounded-full text-[10px] font-medium font-mono bg-hm-accent/10 text-hm-accent hover:bg-hm-accent/16 transition whitespace-nowrap tabular-nums cursor-pointer"
                  title={`切换至 ${otherFam.toUpperCase()} 查看已勾选的 ${otherSel} 条对比链路`}
                >
                  <span>{otherFam === 'ipv6' ? 'IPv6' : 'IPv4'}</span>
                  <span>已选 {otherSel}</span>
                </button>
              )}
              {selectedLines.length > 0 && (
                <GlassButton
                  size="sm"
                  material="clear"
                  tone="danger"
                  icon={<X />}
                  iconPosition="start"
                  onClick={onClearSelectedLines}
                >
                  清空 ({selectedLines.length})
                </GlassButton>
              )}
            </>}
            options={<>
              {onAdvanceSourceCycle && (
                <GlobePlaybackButton playing={playingTour} label={playingTour ? '暂停观测源轮播' : '播放观测源轮播'}
                  onClick={playingTour ? () => {
                    setChinaAutoCycle(false);
                    onPickSource(selectedSourcePubId);
                  } : onClearSource} />
              )}
              {desktopTopRightSlot}
            </>}
          />
        }
        renderGlobe={(layout: ChinaISPStageGlobeLayout) => (
          <RetryableLazy
            loader={loadChinaReturnGlobe}
            errorLabel="回国路由 3D 地球加载失败，请检查网络连接后重试"
            minHeight="100%"
            fallback={
              <div className="h-full w-full">
                <GlobeLoadingPlaceholder height="100%" label="正在加载回国路由地图…" />
              </div>
            }
            props={{
              ...globeProps,
              immersive: true,
              height: '100%',
              viewportInsetRight: layout.insetRight,
              viewportInsetTop: layout.insetTop,
              viewportInsetBottom: layout.insetBottom,
              controlsTopOffset: layout.controlsTopOffset,
              legendBottomOffset: layout.legendBottomOffset,
              hideLegend: layout.hideLegend,
            }}
          />
        )}
        bottomOverlay={
          <ChinaISPMatrix
            floating
            onExpandedChange={setMatrixExpanded}
            metricStat={metricStat}
            family={effectiveChinaFamily}
            highlightedIsp={effectivePublicChinaIsp}
            autoCycle={chinaAutoCycle}
            rotationClock={publicChinaRotationClock}
            windowLabel="6h"
            availableIspCount={availablePublicChinaIsps.length}
            topBanner={topBanner}
            onSelectIsp={handleManualPickPublicIsp}
            onHoverCell={setChinaHoveredCell}
            isDomesticSource={domesticSource}
            cells={publicMatrixCells}
          />
        }
        splitTrendPanel={splitTrendPanel}
        belowTrendPanel={belowTrendPanel}
      />
    );
});
PublicChinaIspSection.displayName = 'PublicChinaIspSection';

interface PublicGlobalListViewProps {
  hosts: any[];
  globalSources: any[];
  backbone: BackboneTopologyData | undefined;
  selectedSourcePubId: string;
  metricStat: 'p50' | 'p95' | 'max';
  metricLabel: 'P50' | 'P95' | 'MAX';
  showNetworkAlerts: boolean;
  globalSourceIdSet: Set<string>;
  chinaSourceIdSet: Set<string>;
  onSelectGlobalSource: (pubId: string, switchToGlobe?: boolean) => void;
  onJumpChinaNode?: (pubId: string) => void;
}

/** 全球网络「列表视图」：融合全部公开节点主机状态与 Peer 均延迟（零 vendor / 零 IP / 零 hostname） */
const PublicGlobalListView: React.FC<PublicGlobalListViewProps> = React.memo(({
  hosts,
  globalSources,
  backbone,
  selectedSourcePubId,
  metricStat,
  metricLabel,
  showNetworkAlerts,
  globalSourceIdSet,
  chinaSourceIdSet,
  onSelectGlobalSource,
  onJumpChinaNode,
}) => {
  const bbByKey = useMemo(() => {
    const byId = new Map<string, any>();
    for (const n of backbone?.nodes || []) {
      if (n?.id) byId.set(String(n.id).replace(/^peer:/, '').trim(), n);
    }
    return byId;
  }, [backbone]);

  const srcMetaById = useMemo(() => {
    const m = new Map<string, any>();
    for (const s of globalSources) {
      if (s?.source_public_id) m.set(s.source_public_id, s);
    }
    return m;
  }, [globalSources]);

  const rows = useMemo(() => {
    const list: any[] = [];
    const seen = new Set<string>();
    for (const h of hosts) {
      const pid = String(h?.public_id || '');
      if (!pid || seen.has(pid)) continue;
      seen.add(pid);
      const bb = bbByKey.get(pid) || null;
      const sm = srcMetaById.get(pid) || null;
      list.push({
        ...publicHostRow(h),
        alias: h.alias || sm?.source_alias || pid,
        iata: String(h.iata || sm?.source_iata || bb?.iata || '').trim().toUpperCase(),
        region: h.region || sm?.source_region || bb?.region || '',
        country_code: h.country_code || '',
        lat: h.lat ?? sm?.source_lat ?? bb?.lat,
        lon: h.lon ?? sm?.source_lon ?? bb?.lon,
        bb,
        worst_state: showNetworkAlerts ? sm?.worst_state : undefined,
        alert_count: showNetworkAlerts ? sm?.alert_count : 0,
        canSelectGlobal: globalSourceIdSet.has(pid),
        canJumpChina: Boolean(onJumpChinaNode && chinaSourceIdSet.has(pid)),
      });
    }
    // 补齐仅开放了全球网络观测但未开启主机状态卡片的节点
    for (const s of globalSources) {
      const pid = String(s?.source_public_id || '');
      if (!pid || seen.has(pid)) continue;
      seen.add(pid);
      const bb = bbByKey.get(pid) || null;
      list.push({
        public_id: pid,
        alias: s.source_alias || pid,
        iata: String(s.source_iata || bb?.iata || '').trim().toUpperCase(),
        region: s.source_region || bb?.region || '',
        country_code: s.source_country_code || '',
        lat: s.source_lat ?? bb?.lat,
        lon: s.source_lon ?? bb?.lon,
        hasHostMetrics: false,
        online: true,
        stale: false,
        billing: null,
        bb,
        worst_state: showNetworkAlerts ? s.worst_state : undefined,
        alert_count: showNetworkAlerts ? s.alert_count : 0,
        canSelectGlobal: true,
        canJumpChina: Boolean(onJumpChinaNode && chinaSourceIdSet.has(pid)),
      });
    }
    return list;
  }, [hosts, globalSources, bbByKey, srcMetaById, showNetworkAlerts, globalSourceIdSet, chinaSourceIdSet, onJumpChinaNode]);

  const hasAnyPeer = rows.some((r) => Boolean(r.bb && (r.bb.avg_p50_ms > 0 || r.bb.v4_p50_ms > 0 || r.bb.v6_p50_ms > 0)));
  const pickBbMs = (bb: any, stack: 'v4' | 'v6' | 'all'): number => {
    if (!bb) return 0;
    if (stack === 'v4') {
      return Number(metricStat === 'p95' ? bb.v4_p95_ms : metricStat === 'max' ? bb.v4_max_ms : bb.v4_p50_ms) || 0;
    }
    if (stack === 'v6') {
      return Number(metricStat === 'p95' ? bb.v6_p95_ms : metricStat === 'max' ? bb.v6_max_ms : bb.v6_p50_ms) || 0;
    }
    return Number(metricStat === 'p95' ? bb.avg_p95_ms : metricStat === 'max' ? bb.avg_max_ms : bb.avg_p50_ms) || 0;
  };


  return (
    <PublicHostList
      rows={rows}
      metricTitle={hasAnyPeer ? `Peer 均 ${metricLabel}` : undefined}
      actionTitle="视图"
      decorate={r => {
        const isActiveSrc = r.canSelectGlobal && r.public_id === selectedSourcePubId;
        const v4Ms = pickBbMs(r.bb, 'v4');
        const v6Ms = pickBbMs(r.bb, 'v6');
        const allMs = pickBbMs(r.bb, 'all');
        const loss = Number(r.bb?.avg_loss_pct ?? 0);
        const srcState = showNetworkAlerts ? normalizeHealthState(r.worst_state) : 'healthy';
        const srcAlertMeta =
          showNetworkAlerts && (isAlertState(srcState) || srcState === 'recovering')
            ? healthStateMeta(srcState)
            : null;
        return {
          active: isActiveSrc,
          select: r.canSelectGlobal ? () => onSelectGlobalSource(r.public_id, false) : undefined,
          badges: <>
            {isActiveSrc && (
              <span className="px-1.5 py-0.5 rounded-full bg-hm-accent/14 text-hm-accent text-[9.5px] font-semibold shrink-0">
                观测源
              </span>
            )}
            {srcAlertMeta && (
              <span
                className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded-full text-[9.5px] font-medium shrink-0 ${srcAlertMeta.textClass} bg-black/[0.04] dark:bg-white/[0.06]`}
              >
                <span className={`size-1.5 rounded-full ${srcAlertMeta.dotClass}`} />
                {srcAlertMeta.label}
                {r.alert_count > 0 ? ` ${r.alert_count}` : ''}
              </span>
            )}
          </>,
          metric: <>
            {v4Ms > 0 || v6Ms > 0 ? (
              <span className="inline-flex items-center justify-end gap-2">
                {v4Ms > 0 && (
                  <span className="inline-flex items-center gap-1">
                    <span className="text-[9px] px-1 rounded bg-black/[0.05] dark:bg-white/[0.09] text-[var(--hm-muted)]">v4</span>
                    <span style={{ color: latencyColor(v4Ms, loss, '', !showNetworkAlerts) }} className="font-semibold">
                      {fmtLatency(v4Ms, loss, '').replace(/\s+ms$/i, 'ms')}
                    </span>
                  </span>
                )}
                {v6Ms > 0 && (
                  <span className="inline-flex items-center gap-1">
                    <span className="text-[9px] px-1 rounded bg-black/[0.05] dark:bg-white/[0.09] text-[var(--hm-muted)]">v6</span>
                    <span style={{ color: latencyColor(v6Ms, loss, '', !showNetworkAlerts) }} className="font-semibold">
                      {fmtLatency(v6Ms, loss, '').replace(/\s+ms$/i, 'ms')}
                    </span>
                  </span>
                )}
              </span>
            ) : allMs > 0 ? (
              <span style={{ color: latencyColor(allMs, loss, '', !showNetworkAlerts) }} className="font-semibold">
                {fmtLatency(allMs, loss, '').replace(/\s+ms$/i, 'ms')}
              </span>
            ) : (
              <span className="text-[var(--hm-muted)]">—</span>
            )}
          </>,
          actions: (
            <div className="inline-flex items-center justify-end gap-1">
              {r.canSelectGlobal && (
                <button
                  type="button"
                  onClick={() => onSelectGlobalSource(r.public_id, true)}
                  title={`在地球视图中聚焦「${r.alias}」`}
                  aria-label={`在地球视图中聚焦 ${r.alias}`}
                  className="inline-flex items-center justify-center w-7 h-7 rounded-full text-[var(--hm-muted)] hover:text-hm-accent hover:bg-hm-accent/10 transition cursor-pointer"
                >
                  <Globe className="size-3.5" />
                </button>
              )}
              {r.canJumpChina && (
                <button
                  type="button"
                  onClick={() => onJumpChinaNode?.(r.public_id)}
                  title={`查看「${r.alias}」的中国四网监控`}
                  aria-label={`查看 ${r.alias} 的中国四网监控`}
                  className="inline-flex items-center justify-center w-7 h-7 rounded-full text-[var(--hm-muted)] hover:text-hm-accent hover:bg-hm-accent/10 transition cursor-pointer"
                >
                  <Grid3X3 className="size-3.5" />
                </button>
              )}
            </div>
          ),
          compactMetric: <>
            {allMs > 0 && (
              <span
                className="font-mono text-[11px] font-semibold tabular-nums"
                style={{ color: latencyColor(allMs, loss, '', !showNetworkAlerts) }}
              >
                {fmtLatency(allMs, loss, '').replace(/\s+ms$/i, 'ms')}
              </span>
            )}
          </>,
          compactActions: <>
            {r.canJumpChina && (
              <button
                type="button"
                onClick={() => onJumpChinaNode?.(r.public_id)}
                className="px-2 py-0.5 rounded-full bg-hm-accent/12 text-hm-accent font-sans text-[10px] font-medium"
              >
                四网
              </button>
            )}
          </>,
        };
      }}
    />
  );
});
PublicGlobalListView.displayName = 'PublicGlobalListView';

interface PublicGlobalNetworkSectionProps {
  routePanel?: React.ReactNode;
  onOpenRoute?: () => void;
  closeTrace: () => void;
  endpoints: React.ReactNode;
  family: GlobalTraceFamily;
  onFamilyChange: (family: GlobalTraceFamily) => void;
  onInspectTrace: (point: GeoNodePoint) => void;
  missingPeer: boolean;
  showChinaPoints: boolean;
  canShowChinaPoints: boolean;
  onToggleChinaPoints: (visible: boolean) => void;
  failed: boolean;
  onRetry: () => void;
  isMobile: boolean;
  viewMode: PublicGlobalViewMode;
  onChangeViewMode: (next: PublicGlobalViewMode) => void;
  focusRegion: GlobeRegionKey;
  onChangeFocusRegion: (next: GlobeRegionKey) => void;
  metricStat: 'p50' | 'p95' | 'max';
  globalBackbonePreview: boolean;
  onPreviewModeChange: (v: boolean) => void;
  onChartInteraction: () => void;
  selectedGlobalGeoId: string;
  selectedGlobalFocusKeys: string[] | null;
  selectedGlobalFocusLabel: string;
  onClearGlobalGeoFocus: () => void;
  sourcePublicId: string;
  sourceLabel: string;
  geoSource: { id: string; name: string; iata?: string; lat: number; lon: number } | undefined;
  geoTargets: GeoNodePoint[];
  backbone: BackboneTopologyData | undefined;
  metricLabel: 'P50' | 'P95' | 'MAX';
  lightTheme: boolean;
  publicGlobalSourcePicker: WorldGeoSourcePickerConfig;
  lockSourceNonce: number;
  onUnlockSource: () => void;
  sortedGlobalTargets: any[];
  traceActions: ReadonlyMap<string, () => void>;
  hasGlobalNetwork: boolean;
  netLoading: boolean;
  hosts: any[];
  globalSources: any[];
  hostTelemetry: GeoHostTelemetry[];
  globalSourceIdSet: Set<string>;
  chinaSourceIdSet: Set<string>;
  onSelectGlobalSourceFromList: (pubId: string, switchToGlobe?: boolean) => void;
  onJumpChinaNode?: (pubId: string) => void;
  showNetworkAlerts: boolean;
  publicGlobalHealthGroups: HealthGroupItem[];
  publicGlobalMemberMetaMap: Record<string, LinkHealthGroupMemberMeta>;
  publicSelectedGlobalMemberIds: Set<string>;
  onFocusGlobalGroup: (group: HealthGroupItem, primaryIsp?: string) => void;
  onCompareGlobalGroup: (members: string[], group: HealthGroupItem) => void;
  chartOpen: boolean;
  onChartOpenChange: (open: boolean) => void;
  onInspectTarget: (point: GeoNodePoint) => void;
  targetSourceId?: string;
}

/** 隔离全球网络 hover 高亮态，避免图例悬停触发 PublicPortal 根组件全页 diff */
const PublicGlobalNetworkSection: React.FC<PublicGlobalNetworkSectionProps> = React.memo(({
  isMobile,
  viewMode,
  onChangeViewMode,
  focusRegion,
  onChangeFocusRegion,
  metricStat,
  globalBackbonePreview,
  onPreviewModeChange,
  onChartInteraction,
  selectedGlobalGeoId,
  selectedGlobalFocusKeys,
  selectedGlobalFocusLabel,
  onClearGlobalGeoFocus,
  sourcePublicId,
  sourceLabel,
  geoSource,
  geoTargets,
  backbone,
  metricLabel,
  lightTheme,
  publicGlobalSourcePicker,
  lockSourceNonce,
  onUnlockSource,
  sortedGlobalTargets,
  traceActions,
  hasGlobalNetwork,
  netLoading,
  hosts,
  globalSources,
  hostTelemetry,
  globalSourceIdSet,
  chinaSourceIdSet,
  onSelectGlobalSourceFromList,
  onJumpChinaNode,
  showNetworkAlerts,
  publicGlobalHealthGroups,
  publicGlobalMemberMetaMap,
  publicSelectedGlobalMemberIds,
  onFocusGlobalGroup,
  onCompareGlobalGroup,
  chartOpen, onChartOpenChange, onInspectTarget, targetSourceId,
  endpoints, family, onFamilyChange, onInspectTrace, missingPeer, failed, onRetry,
  routePanel, onOpenRoute, closeTrace,
  canShowChinaPoints, showChinaPoints, onToggleChinaPoints,
}) => {
  const [soloRoute, setSoloRoute] = useState<string | null>(null);
  const [regionFocusRequest, setRegionFocusRequest] = useState(0);
  const [hoveredGlobalTargetId, setHoveredGlobalTargetId] = useState<string | null>(null);
  useEffect(() => {
    setHoveredGlobalTargetId(null);
    setSoloRoute(null);
  }, [sourcePublicId, lockSourceNonce]);
  const topology: 'source' | 'backbone' = lockSourceNonce || chartOpen ? 'source' : 'backbone';
  const returnToBackbone = useCallback(() => {
    setHoveredGlobalTargetId(null);
    setSoloRoute(null);
    onUnlockSource();
  }, [onUnlockSource]);

  const showBackboneTitle =
    focusRegion === 'GLOBAL' &&
    globalBackbonePreview &&
    !selectedGlobalGeoId &&
    !hoveredGlobalTargetId;

  const selectChartRoute = useCallback((id: string | null) => {
    setSoloRoute(id);
    if (id) {
      onChangeFocusRegion('GLOBAL');
      onChartInteraction();
    }
  }, [onChangeFocusRegion, onChartInteraction]);

  const inspectSource = useCallback(() => {
    onClearGlobalGeoFocus();
    onChartInteraction();
    onChartOpenChange(true);
  }, [onClearGlobalGeoFocus, onChartInteraction, onChartOpenChange]);
  const worldMapProps = useMemo(
    () => ({
      source: geoSource,
      topology: hasGlobalNetwork ? topology : undefined,
      onSelectTrace: onInspectTrace,
      targets: geoTargets,
      backbone,
      focusRegion,
      regionFocusRequest,
      metricLabel,
      height: '100%',
      fitOverview: true,
      allowFullscreen: true,
      fullscreenTitle: showBackboneTitle
        ? '全球网络 · 节点与骨干拓扑'
        : `全球网络 · ${sourceLabel || '—'}`,
      routeTargetId: selectedGlobalGeoId || soloRoute || undefined,
      selectedTargetId: hoveredGlobalTargetId || selectedGlobalGeoId || soloRoute || undefined,
      sourcePicker: publicGlobalSourcePicker,
      onSelectTarget: onInspectTarget,
      onInspectSource: inspectSource, detailPanelOpen: chartOpen, targetSourceId,
      onPreviewModeChange,
      lockSourceNonce,
      onUnlockSource: returnToBackbone,
      loading: netLoading,
      hostTelemetry,
      onOpenChinaNet: onJumpChinaNode,
      suppressAlerts: !showNetworkAlerts,
      previewBadgeLabel: '全球网络',
    }),
    [
      geoSource,
      geoTargets,
      backbone,
      focusRegion,
      regionFocusRequest,
      metricLabel,
      showBackboneTitle,
      sourceLabel,
      hoveredGlobalTargetId,
      selectedGlobalGeoId,
      soloRoute,
      publicGlobalSourcePicker, onInspectTarget, inspectSource, chartOpen, targetSourceId,
      onPreviewModeChange,
      lockSourceNonce,
      returnToBackbone, topology, hasGlobalNetwork, onInspectTrace,
      netLoading,
      hostTelemetry,
      onJumpChinaNode,
      showNetworkAlerts,
    ]
  );

  const safeChartTargets = useMemo(() => {
    if (showNetworkAlerts) return sortedGlobalTargets;
    return sortedGlobalTargets.map((t) =>
      t?.health
        ? {
            ...t,
            health: {
              state: 'healthy',
              flow_state: 'healthy',
              suppressed: true,
              baseline_p50_ms: t.health.baseline_p50_ms,
              baseline_mad_ms: t.health.baseline_mad_ms,
            },
          }
        : t
    );
  }, [sortedGlobalTargets, showNetworkAlerts]);

  const tlsChartProps = useMemo(
    () => ({
      sourcePublicId,
      sourceLabel,
      targets: safeChartTargets,
      familyFilter: family, setFamilyFilter: onFamilyChange,
      traceActions,
      metricStat,
      lightTheme,
      selectedFocusKeys: selectedGlobalFocusKeys,
      selectedFocusLabel: selectedGlobalFocusLabel,
      onClearFocus: onClearGlobalGeoFocus,
      onHighlightTargetId: setHoveredGlobalTargetId,
      onSelectRoute: selectChartRoute,
    }),
    [
      sourcePublicId,
      sourceLabel,
      safeChartTargets, family, onFamilyChange,
      traceActions,
      metricStat,
      lightTheme,
      selectedGlobalFocusKeys,
      selectedGlobalFocusLabel,
      onClearGlobalGeoFocus,
      selectChartRoute,
    ]
  );

  const closeChart = () => {
    onChartOpenChange(false);
    onClearGlobalGeoFocus();
    setSoloRoute(null);
    setHoveredGlobalTargetId(null);
  };
  const noTarget = sortedGlobalTargets.length === 0;
  const message = failed && !targetSourceId ? (
    <div role="alert" className="pointer-events-auto flex items-center gap-2">
      加载观测源失败
      <button className="hm-pill-btn h-7 px-3" onClick={onRetry}>重新加载</button>
    </div>
  ) : !targetSourceId ? '正在加载观测源…'
    : noTarget ? '当前观测源暂无公开的直连数据'
    : missingPeer ? '当前观测源没有到这个目标的公开线路，请选择其他目标。' : null;
  const latency = chartOpen && hasGlobalNetwork && (message
    ? <div role="status" className="flex justify-center p-8 text-xs text-[var(--hm-muted)]">{message}</div> :
    <div onPointerDownCapture={onChartInteraction} onKeyDownCapture={onChartInteraction}>
      <RetryableLazy
        loader={loadPublicGlobalTLSChart}
        errorLabel="TLS 节点延迟折线图加载失败，请检查网络连接后重试"
        minHeight={isMobile ? 320 : 420}
        fallback={
          <div className="hm-card p-5 space-y-3.5">
            <div className="flex items-center justify-between gap-2">
              <Skeleton className="h-4 w-52" />
              <Skeleton className="h-7 w-44 rounded-full" />
            </div>
            <ChartLoadingSkeleton
              height={isMobile ? 240 : 350}
              label="正在加载 TLS 节点延迟趋势…"
              showLegendPills
              legendCount={8}
            />
          </div>
        }
        props={tlsChartProps}
      />
    </div>
  );
  const chart = (routePanel || onOpenRoute) && !message ? (
    <div className="@container/link space-y-2">
      <div className={routePanel ? 'hm-route-layout' : ''}>
        <LinkDetailTabs view={routePanel ? 'trace' : 'latency'} chart="trend" hasTrace hasHistogram={false}
          onViewChange={view => view === 'trace' ? onOpenRoute?.() : closeTrace()} onChartChange={() => {}} />
        {routePanel}
      </div>
      {!routePanel && latency}
    </div>
  ) : latency;
  const viewSwitch = (
    <SegmentedControl
      size="xs"
      aria-label="切换全球视图与列表视图"
      value={viewMode}
      onChange={(v) => {
        onChangeViewMode(v);
        if (v === 'list') {
          closeChart();
        }
      }}
      options={[
        {
          value: 'globe',
          label: '',
          icon: <Globe />,
          title: '全球视图',
          'aria-label': '全球视图',
        },
        {
          value: 'list',
          label: '',
          icon: <Table2 />,
          title: '列表视图',
          'aria-label': '列表视图',
        },
      ]}
    />
  );
  const globe = (insetRight: number, viewportInsetTop: number, controlsTopOffset: number) => (
    <RetryableLazy loader={loadWorldGeoMap}
      errorLabel="全球 3D 地球组件加载失败，请检查网络连接后重试" minHeight="100%"
      fallback={<GlobeLoadingPlaceholder height="100%" label="正在加载全球网络地图…" />}
      props={{ ...worldMapProps, viewportInsetRight: insetRight, viewportInsetTop, controlsTopOffset }} />
  );

  return (
    <div className="space-y-5">
      <div className="min-w-0">
        {viewMode === 'globe' ? (
          <GlobalGlobeStage open={chartOpen} onClose={closeChart} focusRequest={lockSourceNonce}
            panel={chart} heading={endpoints}
            toolbar={<GlobalMapToolbar region={focusRegion} picker={publicGlobalSourcePicker}
              onRegionChange={next => { onChangeFocusRegion(next); setRegionFocusRequest(n => n + 1); }}
              observation={hasGlobalNetwork ? {
                visitor: true,
                topology,
                onChange: mode => mode === 'backbone' ? returnToBackbone()
                  : publicGlobalSourcePicker.onSelectSource(sourcePublicId),
                endpoints: !chartOpen && endpoints,
                notice: !chartOpen && message && topology === 'source' && (
                  <div className="hm-globe-strip mx-auto mt-1.5 w-fit max-w-full px-3 py-1.5 text-[11px]">{message}</div>
                ),
              } : undefined}>
              {hasGlobalNetwork && !chartOpen && !noTarget && (
                <button className="hm-pill-btn hm-public-trend h-7 gap-1 px-2" type="button"
                  aria-label="链路趋势" title="链路趋势" onClick={inspectSource}>
                  <Activity size={13} /><span>链路趋势</span>
                </button>
              )}
              {canShowChinaPoints && (
                <label className="inline-flex h-7 cursor-pointer items-center gap-2 whitespace-nowrap text-[11px] font-medium">
                  中国四网观测点
                  <Switch size="sm" aria-label="显示中国四网观测点" checked={showChinaPoints} onChange={onToggleChinaPoints} />
                </label>
              )}
              {viewSwitch}
            </GlobalMapToolbar>}>
            {globe}
          </GlobalGlobeStage>
        ) : (
          <>
          <div className="mb-2 flex justify-end">{viewSwitch}</div>
          <PublicGlobalListView
            hosts={hosts}
            globalSources={globalSources}
            backbone={backbone}
            selectedSourcePubId={sourcePublicId}
            metricStat={metricStat}
            metricLabel={metricLabel}
            showNetworkAlerts={showNetworkAlerts}
            globalSourceIdSet={globalSourceIdSet}
            chinaSourceIdSet={chinaSourceIdSet}
            onSelectGlobalSource={onSelectGlobalSourceFromList}
            onJumpChinaNode={onJumpChinaNode}
          />
          </>
        )}
      </div>
      {showNetworkAlerts && (
        <LinkHealthBanner
          variant="card"
          compact={isMobile}
          groups={publicGlobalHealthGroups}
          memberMetaMap={publicGlobalMemberMetaMap}
          selectedMembers={publicSelectedGlobalMemberIds}
          onFocusGroup={onFocusGlobalGroup}
          onCompareGroup={onCompareGlobalGroup}
        />
      )}

    </div>
  );
});
PublicGlobalNetworkSection.displayName = 'PublicGlobalNetworkSection';

export function usePublicNetwork({ data, hosts, tab, setTab, lightTheme, isMobile, aliveRef, nodeStatus }: OverviewInput): PublicOverview {
  const [netCache, setNetCache] = useState<Record<string, any>>({});
  const [netLoading, setNetLoading] = useState(false);
  const [failedSource, setFailedSource] = useState('');
  const [globalViewMode, setGlobalViewMode] = useState<PublicGlobalViewMode>('globe');
  const [chinaTourRequest, setChinaTourRequest] = useState(0);
  const [chinaSourceLocked, setChinaSourceLocked] = useState<boolean>(false);
  const [chinaTrendDismissed, setChinaTrendDismissed] = useState<boolean>(false);
  const [chinaChartHoveredRoute, setChinaChartHoveredRoute] = useState<ChinaISPMatrixHoverPos | null>(null);
  const [globalSourcePubId, setGlobalSourcePubId] = useState('');
  const [chinaSourcePubId, setChinaSourcePubId] = useState('');
  const selectedSourcePubId = tab === 'china' ? chinaSourcePubId || globalSourcePubId : globalSourcePubId;
  const [chinaProto, setChinaProto] = useState<'tcp' | 'icmp'>('tcp');
  const [chinaFamily, setChinaFamily] = useState<'ipv4' | 'ipv6'>('ipv4');
  const [globalBackbonePreview, setGlobalBackbonePreview] = useState<boolean>(false);
  const [lockSourceNonce, setLockSourceNonce] = useState<number>(0);
  const [selectedMetricStat, setMetricStat] = useState<'p50' | 'p95' | 'max'>('p50');
  const metricStat = tab === 'global' ? 'p50' : selectedMetricStat;
  const [seriesRangeHours, setSeriesRangeHours] = useState<number>(6);
  const [customSeriesWindow, setCustomSeriesWindow] = useState<{ fromMs: number; toMs: number } | null>(null);
  const [focusRegion, setFocusRegion] = useState<GlobeRegionKey>('GLOBAL');

  const [selectedGlobalGeoId, setSelectedGlobalGeoId] = useState<string>('');
  const [globalPeer, setGlobalPeer] = useState('');
  const [globalFamily, setGlobalFamily] = useState<GlobalTraceFamily>('ipv4');
  const [showChinaPoints, setShowChinaPoints] = useState(false);
  const [groupFocusKeys, setSelectedGlobalFocusKeys] = useState<string[] | null>(null);
  const [groupFocusLabel, setSelectedGlobalFocusLabel] = useState<string>('');

  const [selected, setSelectedLines] = useState<PublicSelectedLine[]>([]);
  const [pinned, setPinnedLines] = useState<PublicPinnedLine[]>([]);
  const [chinaChartMode, setChinaChartMode] = useState<'smokeping' | 'overlay'>('smokeping');
  const netReqRef = useRef(0);
  const publicChinaTrendRef = useRef<HTMLDivElement | null>(null);
  const [publicChartOpen, setPublicChartOpen] = useState(false);
  const [traceCursor, setTraceCursor] = useState<TraceCursor | null>(null);
  const [traceKey, setTraceKey] = useState('');
  const closeTrace = useCallback(() => setTraceKey(''), []);

  // 新发布的目录可能收回部分对端。使旧版缓存及仍在途的请求一起失效。
  const projectionVersion = data?.config?.projection_version;
  const projectionRef = useRef(projectionVersion);
  useLayoutEffect(() => {
    if (projectionRef.current === projectionVersion) return;
    projectionRef.current = projectionVersion;
    netReqRef.current++;
    setNetCache({});
    setFailedSource('');
    setNetLoading(false);
    closeTrace();
  }, [projectionVersion, closeTrace]);

  // 老版摘要接口不可用时，完整概览已包含观测源快照。
  useEffect(() => {
    if (!data?.networks && !data?.network) return;
    const fallback = data;
    const map: Record<string, any> = {};
    if (Array.isArray(fallback?.networks)) {
      fallback.networks.forEach((n: any) => {
        if (n?.source_public_id) {
          map[n.source_public_id] = n.backbone ? n : (fallback.backbone ? { ...n, backbone: fallback.backbone } : n);
        }
      });
    }
    if (fallback?.network?.source_public_id && !map[fallback.network.source_public_id]) {
      const n = fallback.network;
      map[n.source_public_id] = n.backbone ? n : (fallback.backbone ? { ...n, backbone: fallback.backbone } : n);
    }
    if (Object.keys(map).length > 0) {
      setNetCache(map);
    }
  }, [data]);

  const cfg = data?.config || {};
  const showNetworkAlerts = cfg.show_network_alerts !== false;
  const networkSources: any[] = useMemo(() => {
    if (Array.isArray(data?.network_sources)) return data.network_sources;
    if (Array.isArray(data?.networks) && data.networks.length > 0) return data.networks;
    if (data?.network) return [data.network];
    return [];
  }, [data]);

  const publishedChinaSources = useMemo(() => networkSources.filter(n => n.allow_china_isp === true), [networkSources]);
  const chinaSources = useMemo(() => publishedChinaSources.filter(hasCurrentPublicChinaTargets), [publishedChinaSources]);
  const unavailableChinaSources = useMemo(() => publishedChinaSources.filter(n => !hasCurrentPublicChinaTargets(n)), [publishedChinaSources]);
  const publicChinaMarkers = useMemo<ChinaReturnSource[]>(() => chinaSources.filter(n =>
    n.source_public_id && Number.isFinite(n.source_lat) && Number.isFinite(n.source_lon) && (n.source_lat || n.source_lon)
  ).map(n => ({ id: n.source_public_id, name: n.source_alias || n.source_iata, iata: n.source_iata,
    lat: n.source_lat, lon: n.source_lon })), [chinaSources]);
  const globalSources: any[] = useMemo(
    () => networkSources.filter((n) => (typeof n.allow_global_net === 'boolean' ? n.allow_global_net : true)),
    [networkSources]
  );

  // 中国四网节点按大洲归类（仅展示有节点的大洲，空大洲自动省略）
  const configuredChinaGroups = useMemo(() => {
    const hostByPubId = new Map<string, any>();
    for (const h of hosts) {
      if (h?.public_id) hostByPubId.set(h.public_id, h);
    }
    return groupNodesByContinent(chinaSources, (n) => {
      const hm = hostByPubId.get(n.source_public_id);
      return {
        countryCode: n.source_country_code || hm?.country_code,
        iata: n.source_iata || hm?.iata,
        region: n.source_region || hm?.region,
        name: n.source_alias || hm?.alias,
        lat: n.source_lat ?? hm?.lat,
        lon: n.source_lon ?? hm?.lon,
        sortLabel: n.source_alias || '',
      };
    });
  }, [chinaSources, hosts]);

  // 与页面大洲分组展示顺序 100% 一致的扁平中国四网节点队列（供未选中节点时自动顺序循环播放）
  const orderedChinaSources = useMemo(() => configuredChinaGroups.flatMap(g => g.items), [configuredChinaGroups]);
  const groupedChinaSources = useMemo(() => unavailableChinaSources.length
    ? [...configuredChinaGroups, { key: 'unconfigured', label: '未配置四网回程监测', items: unavailableChinaSources }]
    : configuredChinaGroups, [configuredChinaGroups, unavailableChinaSources]);

  const chinaSourceIdSet = useMemo(
    () => new Set(chinaSources.map((n) => String(n.source_public_id || ''))),
    [chinaSources]
  );
  const globalSourceIdSet = useMemo(
    () => new Set(globalSources.map((n) => String(n.source_public_id || ''))),
    [globalSources]
  );

  // 融合进全球网络 3D 地球节点卡片与浮窗的脱敏主机运行态指标（零 IP / hostname / host_id / vendor）
  const publicHostTelemetry = useMemo<GeoHostTelemetry[]>(() => {
    return hosts
      .filter((h) => h?.public_id)
      .map((h) => ({
        id: String(h.public_id),
        alias: String(h.alias || h.public_id),
        iata: h.iata ? String(h.iata).trim().toUpperCase() : undefined,
        region: h.region || undefined,
        lat: typeof h.lat === 'number' ? h.lat : undefined,
        lon: typeof h.lon === 'number' ? h.lon : undefined,
        online: Boolean(h.online),
        stale: Boolean(h.stale),
        lastSeenMs: typeof h.last_seen_ms === 'number' ? h.last_seen_ms : undefined,
        healthScore: typeof h.health_score === 'number' ? h.health_score : undefined,
        cpuPct: typeof h.cpu_pct === 'number' ? h.cpu_pct : undefined,
        memPct: typeof h.mem_pct === 'number' ? h.mem_pct : undefined,
        rxBps: typeof h.rx_bps === 'number' ? h.rx_bps : undefined,
        txBps: typeof h.tx_bps === 'number' ? h.tx_bps : undefined,
        uptimeSec: typeof h.uptime_sec === 'number' ? h.uptime_sec : undefined,
        billing: h.billing
          ? {
              billedBytes: Number(h.billing.billed_bytes || 0),
              quotaBytes: Number(h.billing.quota_bytes || 0),
              quotaUsedPct: Number(h.billing.quota_used_pct || 0),
              billedP95Mbps: Number(h.billing.billed_p95_mbps || 0),
            }
          : null,
        hasChinaNet: cfg.show_network_tab !== false && chinaSourceIdSet.has(String(h.public_id)),
      }));
  }, [hosts, cfg.show_network_tab, chinaSourceIdSet]);

  // 所有用户手动切源入口统一经此函数：递增 lockSourceNonce 锁定全球地球源中心；初始化与自动轮播/15s 刷新绝不调用
  const holdGlobalChartView = useCallback(() => setLockSourceNonce(n => n || 1), []);
  const pickSourceManually = useCallback((nextPubId: string) => {
    if (!nextPubId || !globalSourceIdSet.has(nextPubId)) return;
    // 交换两端只接受已发布的观测源。其他切源保留对端，等新投影确认后才绘制及读取时序。
    const peer = !publicChartOpen ? '' : globalPeer === nextPubId ? selectedSourcePubId : globalPeer;
    setGlobalPeer(peer);
    // 只带走用户选择，不继承上一对的详情入口。新源必须自己发布了相应方向和地址族。
    const family = (['ipv4', 'ipv6'] as const).find(f => traceKey === publicRouteKey(selectedSourcePubId, globalPeer, f));
    setTraceKey(peer && family ? publicRouteKey(nextPubId, peer, family) : '');
    setGlobalSourcePubId(nextPubId);
    setFocusRegion('GLOBAL');
    setSelectedGlobalGeoId('');
    setSelectedGlobalFocusKeys(null);
    setSelectedGlobalFocusLabel('');
    setLockSourceNonce((n) => n + 1);
  }, [globalSourceIdSet, publicChartOpen, globalPeer, selectedSourcePubId, traceKey]);

  const resumeChinaTour = useCallback(() => {
    setTraceKey('');
    setChinaSourceLocked(false);
    setSelectedLines([]);
    setChinaTrendDismissed(true);
    setChinaChartHoveredRoute(null);
    setChinaTourRequest(n => n + 1);
  }, []);
  const lockChinaSource = useCallback((pubId: string) => {
    if (!chinaSourceIdSet.has(pubId)) return;
    setTraceKey('');
    setChinaSourceLocked(true);
    if (pubId !== selectedSourcePubId) setSelectedLines([]);
    setChinaSourcePubId(pubId);
    setSelectedGlobalGeoId('');
    setSelectedGlobalFocusKeys(null);
    setSelectedGlobalFocusLabel('');
  }, [chinaSourceIdSet, selectedSourcePubId]);
  const handleClickChinaSource = (pubId: string) => {
    if (chinaSourceLocked && pubId === selectedSourcePubId) resumeChinaTour();
    else lockChinaSource(pubId);
  };

  const nextChinaTourId = useMemo(() => {
    const start = orderedChinaSources.findIndex(n => n.source_public_id === selectedSourcePubId);
    for (let i = 1; i < orderedChinaSources.length; i++) {
      const id = orderedChinaSources[(start + i) % orderedChinaSources.length].source_public_id;
      const net = netCache[id];
      if (!net || publicChinaIsps(publicChinaTargets(net.china_isp), chinaProto, chinaFamily).some(isp => isp !== '教育网')) return id;
    }
    return '';
  }, [orderedChinaSources, selectedSourcePubId, netCache, chinaProto, chinaFamily]);
  const handleAdvanceChinaSourceCycle = useCallback(() => {
    if (nextChinaTourId) setChinaSourcePubId(nextChinaTourId);
  }, [nextChinaTourId]);

  const handleSelectGlobalSourceFromList = useCallback(
    (pubId: string, switchToGlobe = false) => {
      pickSourceManually(pubId);
      if (switchToGlobe) {
        setGlobalViewMode('globe');
      }
    },
    [pickSourceManually]
  );

  const handleUnlockGlobalSource = useCallback(() => {
    setLockSourceNonce(0);
    setFocusRegion('GLOBAL');
    setPublicChartOpen(false);
    setGlobalPeer('');
    setSelectedGlobalGeoId('');
    setSelectedGlobalFocusKeys(null);
    setSelectedGlobalFocusLabel('');
    closeTrace();
  }, [closeTrace]);

  const jumpToChinaNode = useCallback(
    (publicId: string) => {
      if (!publicId || cfg.show_network_tab === false || !chinaSourceIdSet.has(publicId)) return;
      setChinaSourceLocked(true);
      setChinaSourcePubId(publicId);
      setTab('china');
      if (typeof window !== 'undefined') {
        window.scrollTo({ top: 0, behavior: 'smooth' });
      }
    },
    [cfg.show_network_tab, chinaSourceIdSet]
  );

  const lastAppliedPublicDefaultRef = useRef<string>('');
  const publicDefaultSourcePubId = String(cfg.default_source_public_id || '').trim();

  useLayoutEffect(() => {
    if (tab !== 'global') lastAppliedPublicDefaultRef.current = '';
    if (tab === 'china') {
      if (!orderedChinaSources.length) {
        setChinaSourcePubId('');
        setChinaSourceLocked(false);
        return;
      }
      if (!selectedSourcePubId || !orderedChinaSources.some((n) => n.source_public_id === selectedSourcePubId)) {
        setChinaSourceLocked(false);
        setChinaSourcePubId(orderedChinaSources[0].source_public_id);
      } else if (!chinaSourcePubId) {
        setChinaSourcePubId(selectedSourcePubId);
      }
      return;
    }
    if (globalSources.length === 0) return;
    const defaultToken = publicDefaultSourcePubId || '__auto_pek__';
    // 从其他分区返回时只从公开目录重选一次，轮询和切换列表不重置交互。
    const entering = lastAppliedPublicDefaultRef.current === '';
    if (entering) handleUnlockGlobalSource();
    const defaultChanged = lastAppliedPublicDefaultRef.current !== defaultToken && lockSourceNonce === 0;
    const needsPick =
      entering || !selectedSourcePubId ||
      !globalSources.some((n) => n.source_public_id === selectedSourcePubId) ||
      defaultChanged;
    if (needsPick) {
      lastAppliedPublicDefaultRef.current = defaultToken;
      const picked = pickDefaultSource(
        globalSources.map((n) => ({
          id: String(n.source_public_id || ''),
          iata: n.source_iata,
          region: n.source_region,
          hasGlobalNet: Boolean(n.has_global_net),
          targetCount: Number(n.target_count || 0),
        })),
        publicDefaultSourcePubId
      );
      if (picked?.id) {
        setGlobalSourcePubId(picked.id);
      }
    }
  }, [tab, orderedChinaSources, globalSources, selectedSourcePubId, chinaSourcePubId, publicDefaultSourcePubId, lockSourceNonce, handleUnlockGlobalSource]);

  // 中国四网自动顺序轮播时，提前静默预加载下一节点快照到缓存，切换零闪烁
  const prefetchPublicNetwork = useCallback((srcPubId: string) => {
    if (!srcPubId) return;
    const version = projectionRef.current;
    apiFetch<any>(`/api/public/network?source_public_id=${encodeURIComponent(srcPubId)}`, {
      skipAuthRedirect: true,
    })
      .then((res) => {
        if (aliveRef.current && projectionRef.current === version && res?.network?.source_public_id === srcPubId) {
          setNetCache((prev) => (Object.hasOwn(prev, srcPubId) ? prev : { ...prev, [srcPubId]: res.network }));
        }
      })
      .catch(() => {});
  }, []);

  useEffect(() => {
    if (tab === 'china' && !chinaSourceLocked && nextChinaTourId && !Object.hasOwn(netCache, nextChinaTourId)) {
      prefetchPublicNetwork(nextChinaTourId);
    }
  }, [tab, chinaSourceLocked, nextChinaTourId, netCache, prefetchPublicNetwork]);

  const loadActiveNetwork = useCallback(async (srcPubId: string, showSpinner = false) => {
    if (!srcPubId) return;
    const seq = ++netReqRef.current;
    if (showSpinner) setNetLoading(true);
    try {
      const res = await apiFetch<any>(`/api/public/network?source_public_id=${encodeURIComponent(srcPubId)}`, {
        skipAuthRedirect: true,
      });
      if (!aliveRef.current || seq !== netReqRef.current) return;
      if (res?.network?.source_public_id === srcPubId) {
        setNetCache((prev) => ({ ...prev, [srcPubId]: res.network }));
        setFailedSource('');
      } else {
        setNetCache((prev) => ({ ...prev, [srcPubId]: null }));
        setFailedSource(srcPubId);
      }
    } catch (err: any) {
      if (!aliveRef.current || seq !== netReqRef.current) return;
      if (err?.status === 403 || err?.status === 404) {
        setNetCache((prev) => ({ ...prev, [srcPubId]: null }));
      }
      setFailedSource(srcPubId);
    } finally {
      if (aliveRef.current && seq === netReqRef.current) setNetLoading(false);
    }
  }, []);

  const isNetworkTabActive = (tab === 'global' && globalSources.length > 0) || (tab === 'china' && chinaSourceIdSet.has(selectedSourcePubId));

  useEffect(() => {
    if (!isNetworkTabActive || !selectedSourcePubId) return;
    const hasCached = Boolean(netCache[selectedSourcePubId]);
    void loadActiveNetwork(selectedSourcePubId, !hasCached);
    const timer = setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      void loadActiveNetwork(selectedSourcePubId, false);
    }, 15000);
    return () => {
      clearInterval(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isNetworkTabActive, selectedSourcePubId, loadActiveNetwork, projectionVersion]);

  useVisibilityRefresh(
    () => {
      if (selectedSourcePubId) void loadActiveNetwork(selectedSourcePubId, false);
    },
    12000,
    Boolean(isNetworkTabActive && selectedSourcePubId)
  );

  // 只展示当前授权的同源快照。明确撤回的源不可回退到旧概览。
  const activeNet = useMemo(() => {
    if (!selectedSourcePubId || (tab === 'china' && !chinaSourceIdSet.has(selectedSourcePubId))) return null;
    let found: any = null;
    if (Object.hasOwn(netCache, selectedSourcePubId)) {
      found = netCache[selectedSourcePubId];
    } else {
      const fromOverview = (data?.networks || []).find((n: any) => n.source_public_id === selectedSourcePubId);
      if (fromOverview) {
        found = fromOverview;
      } else if (data?.network?.source_public_id === selectedSourcePubId) {
        found = data.network;
      }
    }
    if (tab === 'global' && !globalSourceIdSet.has(selectedSourcePubId)) return null;
    return found?.source_public_id === selectedSourcePubId ? found : null;
  }, [netCache, data, selectedSourcePubId, tab, chinaSourceIdSet, globalSourceIdSet]);

  const chinaCells = useMemo(() => activeNet?.allow_china_isp === true && activeNet.has_china_isp !== false
    ? publicChinaTargets(activeNet.china_isp) : [], [activeNet]);
  const cellByKey = useMemo(() => new Map(chinaCells.map(cell => [cell.key, cell])), [chinaCells]);
  // 新快照确认撤下目标时，同步移除对比曲线和地图路径。切源未加载时保留其他公开源的固定曲线。
  const selectedLines = useMemo(() => selected.filter(line => cellByKey.has(line.key)), [selected, cellByKey]);
  const pinnedLines = useMemo(() => pinned.filter(line => chinaSourceIdSet.has(line.source_public_id) &&
    (line.source_public_id !== activeNet?.source_public_id || cellByKey.has(line.key))),
    [pinned, chinaSourceIdSet, activeNet?.source_public_id, cellByKey]);
  useEffect(() => {
    if (tab === 'china' && activeNet && selectedLines.length !== selected.length) setSelectedLines(selectedLines);
    if (pinnedLines.length !== pinned.length) setPinnedLines(pinnedLines);
  }, [tab, activeNet, selected, selectedLines, pinned, pinnedLines]);
  const chinaHasTCP = useMemo(() => chinaCells.some((c) => c.protocol === 'tcp'), [chinaCells]);
  const chinaHasICMP = useMemo(() => chinaCells.some((c) => c.protocol === 'icmp'), [chinaCells]);

  useEffect(() => {
    if (tab !== 'china') return;
    if (chinaProto === 'tcp' && !chinaHasTCP && chinaHasICMP) {
      setChinaProto('icmp');
    } else if (chinaProto === 'icmp' && !chinaHasICMP && chinaHasTCP) {
      setChinaProto('tcp');
    }
  }, [tab, chinaProto, chinaHasTCP, chinaHasICMP]);

  const prevChinaSource = useRef(chinaSourcePubId);
  useEffect(() => {
    if (prevChinaSource.current && prevChinaSource.current !== chinaSourcePubId) setSelectedLines([]);
    prevChinaSource.current = chinaSourcePubId;
  }, [chinaSourcePubId]);

  const prevNetSrcRef = useRef<string>('');
  useEffect(() => {
    const curId = selectedSourcePubId;
    if (prevNetSrcRef.current && prevNetSrcRef.current !== curId) {
      setSelectedGlobalGeoId('');
      setSelectedGlobalFocusKeys(null);
      setSelectedGlobalFocusLabel('');
    }
    prevNetSrcRef.current = curId;
  }, [selectedSourcePubId]);

  const hasGlobalNetwork = cfg.show_network_tab !== false && globalSources.length > 0;
  const hasChinaNetwork = cfg.show_network_tab !== false && publishedChinaSources.length > 0;
  const hasGlobalOverview = hasGlobalNetwork || (cfg.show_nodes_tab !== false && hosts.length > 0);

  const pickMetric = (item: any): number => {
    if (!item) return 0;
    if (metricStat === 'p50') return Number((item.p50_ms > 0 ? item.p50_ms : item.mean_ms) ?? item.p95_ms ?? 0);
    if (metricStat === 'max') return Number(item.max_ms ?? item.p95_ms ?? 0);
    return Number(item.p95_ms ?? item.p50_ms ?? item.mean_ms ?? 0);
  };
  const metricLabel: 'P50' | 'P95' | 'MAX' = metricStat === 'p50' ? 'P50' : metricStat === 'max' ? 'MAX' : 'P95';

  const activeChinaCells = useMemo(() => {
    const filtered = chinaCells.filter((c) => c.protocol === chinaProto);
    return filtered.length > 0 ? filtered : chinaCells;
  }, [chinaCells, chinaProto]);

  const publicChinaFamilyStats = useMemo(() => {
    let v4Total = 0;
    let v6Total = 0;
    let v4Selected = 0;
    let v6Selected = 0;
    const selSet = new Set(selectedLines.map((s) => s.key));
    const curSrc = activeNet?.source_public_id || '';
    const pinSet = new Set(pinnedLines.map((p) => p.pinKey));
    for (const c of activeChinaCells) {
      const isSel = selSet.has(c.key) || pinSet.has(makePublicPinKey(curSrc, c.key));
      if (c.family === 'ipv6') {
        v6Total++;
        if (isSel) v6Selected++;
      } else {
        v4Total++;
        if (isSel) v4Selected++;
      }
    }
    return { v4Total, v6Total, v4Selected, v6Selected };
  }, [activeChinaCells, selectedLines, pinnedLines, activeNet?.source_public_id]);

  const effectiveChinaFamily: 'ipv4' | 'ipv6' = useMemo(() => {
    if (chinaFamily === 'ipv6' && publicChinaFamilyStats.v6Total === 0 && publicChinaFamilyStats.v4Total > 0) {
      return 'ipv4';
    }
    if (chinaFamily === 'ipv4' && publicChinaFamilyStats.v4Total === 0 && publicChinaFamilyStats.v6Total > 0) {
      return 'ipv6';
    }
    return chinaFamily;
  }, [chinaFamily, publicChinaFamilyStats.v4Total, publicChinaFamilyStats.v6Total]);

  const availablePublicChinaIsps = useMemo(() => publicChinaIsps(chinaCells, chinaProto, chinaFamily),
    [chinaCells, chinaProto, chinaFamily]);

  // 按当前协议族各运营商已配置城市的最差健康状态汇总，驱动控制栏微点与 ×1.5 驻留
  const publicIspHealthMap = useMemo<Partial<Record<ChinaReturnISP, LinkHealthState>>>(() => {
    if (!showNetworkAlerts) return {};
    const map: Partial<Record<ChinaReturnISP, LinkHealthState>> = {};
    for (const ispItem of CHINA_RETURN_ISPS) {
      const states: Array<LinkHealthState | string | undefined> = [];
      for (const c of activeChinaCells) {
        if (c.family !== effectiveChinaFamily || c.isp !== ispItem.name) continue;
        if (c.health?.state) states.push(effectiveAlertState(c.health));
      }
      if (states.length > 0) {
        map[ispItem.name] = pickWorstHealthState(states);
      }
    }
    return map;
  }, [showNetworkAlerts, activeChinaCells, effectiveChinaFamily]);

  const handleSwitchPublicChinaFamily = useCallback((next: 'ipv4' | 'ipv6') => {
    setTraceKey('');
    setChinaFamily(next);
  }, []);

  const handleClearSelectedLines = useCallback(() => {
    setTraceKey('');
    setSelectedLines([]);
    setChinaTrendDismissed(false);
    setChinaChartHoveredRoute(null);
  }, []);

  const handleClosePublicChinaTrend = useCallback(() => {
    setTraceKey('');
    setSelectedLines([]);
    setChinaChartHoveredRoute(null);
    if (pinnedLinesRef.current.length > 0) {
      setChinaTrendDismissed(true);
    } else {
      setChinaTrendDismissed(false);
    }
  }, []);

  const allowCompare = data?.config?.show_compare_in_public !== false;
  const pinnedLinesRef = useRef(pinnedLines);
  pinnedLinesRef.current = pinnedLines;
  const selectedLinesRef = useRef(selectedLines);
  selectedLinesRef.current = selectedLines;
  const activeSourcePubId = activeNet?.source_public_id || '';

  const toggleChinaCell = useCallback(
    (cell: PublicChinaCell) => {
      setTraceKey('');
      const key = cell.key;
      const pk = makePublicPinKey(activeSourcePubId, key);
      const isPinned = pinnedLinesRef.current.some((p) => p.pinKey === pk);
      const isSelected = selectedLinesRef.current.some((x) => x.key === key);
      if (isPinned && !isSelected) {
        setPinnedLines((prev) => prev.filter((p) => p.pinKey !== pk));
        return;
      }
      setChinaTrendDismissed(false);
      setSelectedLines((prev) => {
        if (prev.some((x) => x.key === key)) {
          return prev.filter((x) => x.key !== key);
        }
        const nextLine = publicChinaLine(cell);
        if (!allowCompare) return [nextLine];
        return [...prev, nextLine].slice(0, 12);
      });
    },
    [activeSourcePubId, allowCompare]
  );

  const handleComparePublicChinaGroup = useCallback(
    (members: string[], group: HealthGroupItem) => {
      if (!members || members.length === 0) return;
      const wantFam = group.family === 'ipv6' ? 'ipv6' : group.family === 'ipv4' ? 'ipv4' : effectiveChinaFamily;
      const wantProto = String(group.protocol || chinaProto || 'tcp').toLowerCase();
      const matchedCells: PublicChinaCell[] = [];
      const seenKey = new Set<string>();
      for (const pubId of members) {
        const cell =
          chinaCells.find(
            (c) =>
              c.public_target_id === pubId &&
              (c.family === 'ipv6' ? 'ipv6' : 'ipv4') === wantFam &&
              String(c.protocol || 'tcp').toLowerCase() === wantProto
          ) ||
          activeChinaCells.find(
            (c) =>
              c.public_target_id === pubId &&
              (c.family === 'ipv6' ? 'ipv6' : 'ipv4') === wantFam
          ) ||
          chinaCells.find((c) => c.public_target_id === pubId);
        if (!cell) continue;
        const k = cell.key;
        if (seenKey.has(k)) continue;
        seenKey.add(k);
        matchedCells.push(cell);
      }
      if (matchedCells.length === 0) return;

      const curSrc = activeNet?.source_public_id || '';
      const pinSet = new Set(pinnedLines.map((p) => p.pinKey));
      setTraceKey('');
      setChinaTrendDismissed(false);
      setSelectedLines((prev) => {
        if (!allowCompare) {
          return [publicChinaLine(matchedCells[0])];
        }
        const next = prev.slice();
        const existing = new Set(next.map((x) => x.key));
        for (const cell of matchedCells) {
          const k = cell.key;
          if (existing.has(k) || (curSrc && pinSet.has(makePublicPinKey(curSrc, k)))) continue;
          existing.add(k);
          next.push(publicChinaLine(cell));
        }
        return next.slice(0, 12);
      });
      if (typeof window !== 'undefined' && window.innerWidth < 1180) {
        window.setTimeout(() => {
          publicChinaTrendRef.current?.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
        }, 80);
      }
    },
    [effectiveChinaFamily, chinaProto, chinaCells, activeChinaCells, activeNet?.source_public_id, pinnedLines, allowCompare]
  );

  const togglePinPublicLine = useCallback((candidate: PublicPinnedLine) => {
    setPinnedLines((prev) => {
      if (prev.some((p) => p.pinKey === candidate.pinKey)) {
        return prev.filter((p) => p.pinKey !== candidate.pinKey);
      }
      return [...prev, candidate].slice(0, 12);
    });
  }, []);

  const publishedTargets = useMemo(() => {
    if (activeNet?.source_public_id !== selectedSourcePubId || activeNet?.allow_global_net !== true) return [];
    return (activeNet.target_ranking || []).filter((t: any) =>
      typeof t.public_target_id === 'string' && t.public_target_id.startsWith('ptgt_') &&
      (t.route_mode || 'direct') === 'direct' && !t.via_relay && !t.relay_host_id &&
      ((!t.peer_public_id && t.category !== 'mesh') || cfg.show_mesh_in_public === true));
  }, [activeNet, selectedSourcePubId, cfg.show_mesh_in_public]);
  const isChinaPoint = (t: any) => !t.peer_public_id && t.category !== 'mesh' &&
    (t.category === 'china_isp' || t.region === 'CN');
  const canShowChinaPoints = activeNet?.allow_china_isp === true && chinaSourceIdSet.has(selectedSourcePubId) &&
    publishedTargets.some(isChinaPoint);
  const sortedGlobalTargets = useMemo(() => {
    const list: any[] = publishedTargets.filter((t: any) => !isChinaPoint(t) || (canShowChinaPoints && showChinaPoints));
    list.sort((a, b) => {
      const aVal = pickMetric(a);
      const bVal = pickMetric(b);
      const aBad = isProbeTimeout(aVal, a.loss_pct, a.status);
      const bBad = isProbeTimeout(bVal, b.loss_pct, b.status);
      if (aBad !== bBad) return aBad ? 1 : -1;
      return aVal - bVal;
    });
    return list;
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [publishedTargets, showChinaPoints, canShowChinaPoints, metricStat]);

  const traceLinks = useMemo(() => publicTraceLinks({
    tab, config: cfg, sources: networkSources.filter(s => s.source_public_id !== failedSource),
    selectedSourceId: selectedSourcePubId, globalTargets: sortedGlobalTargets,
    chinaCells, pins: pinnedLines, cache: netCache,
  }), [tab, cfg, networkSources, failedSource, selectedSourcePubId, sortedGlobalTargets, chinaCells, pinnedLines, netCache]);
  const traceActions = useMemo(() => new Map(
    Array.from(traceLinks, ([key, link]) => [key, () => {
      if (tab === 'china') {
        setChinaSourceLocked(true);
        setChinaTrendDismissed(false);
        setChinaChartHoveredRoute(null);
        if (link.publicSourceId === selectedSourcePubId) setChinaFamily(link.family);
      }
      setTraceKey(key);
    }] as const)
  ), [traceLinks, tab, selectedSourcePubId]);
  const traceIndex = useMemo(() => publicHistoryIndex(traceLinks, selectedSourcePubId), [traceLinks, selectedSourcePubId]);
  const activeTrace = traceLinks.get(traceKey);
  const chinaTrace = tab === 'china' ? activeTrace : undefined;
  const chinaTraceChoices = useMemo(() => {
    const choices = new Map<string, ChinaTraceTarget>();
    for (const [key, link] of traceLinks) if (link.china) choices.set(key, link.china);
    return choices;
  }, [traceLinks]);
  const tracingCell = chinaTrace && chinaTrace.publicSourceId === selectedSourcePubId
    ? chinaCells.find(cell => makePublicPinKey(selectedSourcePubId, cell.key) === traceKey) : undefined;
  useEffect(() => {
    if (!traceKey || activeTrace) return;
    if (tab === 'global' && globalPeer && !activeNet && failedSource !== selectedSourcePubId &&
        globalSourceIdSet.has(selectedSourcePubId) && cfg.show_global_traces && cfg.show_mesh_in_public) return;
    closeTrace();
  }, [traceKey, activeTrace, closeTrace, tab, globalPeer, activeNet, failedSource, selectedSourcePubId, globalSourceIdSet,
    cfg.show_global_traces, cfg.show_mesh_in_public]);

  const fetchTargets = useMemo<PublicSeriesTarget[]>(() => {
    const list: PublicSeriesTarget[] = [];
    const add = (source: string, key: string, line: PublicSelectedLine) => {
      list.push({
        key,
        source_public_id: source,
        public_target_id: line.public_target_id,
        protocol: line.protocol,
        family: line.family,
        include_meta: true,
      });
    };
    for (const p of pinnedLines) add(p.source_public_id, p.pinKey, p);
    if (activeSourcePubId) {
      for (const line of selectedLines) add(activeSourcePubId, makePublicPinKey(activeSourcePubId, line.key), line);
    }
    return list;
  }, [pinnedLines, selectedLines, activeSourcePubId]);

  const {
    samples: seriesMap, meta: seriesMetaMap, window: seriesWindow, loading: seriesLoading, error: seriesError,
  } = useNetworkSeries({
    scope: 'public',
    enabled: tab === 'china' && !chinaTrendDismissed,
    targets: fetchTargets,
    window: customSeriesWindow,
    hours: seriesRangeHours,
    rangeKey: JSON.stringify(customSeriesWindow ?? seriesRangeHours),
  });

  const smokePingLines: SmokePingLineItem[] = useMemo(() => {
    const curSrcId = activeNet?.source_public_id || '';
    const srcName = activeNet?.source_alias || '';
    const srcIata = activeNet?.source_iata || undefined;
    const out: SmokePingLineItem[] = [];
    const seen = new Set<string>();

    for (const p of pinnedLines) {
      seen.add(p.pinKey);
      const liveCell = p.source_public_id === curSrcId ? cellByKey.get(p.key) : undefined;
      const displayLabel = formatChartLineTitle(p.source_alias, p.label);
      const sMeta = seriesMetaMap[p.pinKey];
      out.push({
        key: p.pinKey,
        label: displayLabel,
        sourceHostId: p.source_public_id,
        sourceHostName: p.source_alias,
        sourceIATA: p.source_iata,
        targetName: p.label,
        targetIATA: liveCell?.iata ?? p.iata,
        protocol: p.protocol,
        family: p.family,
        routePath: liveCell?.route_path ?? p.route_path,
        routeLabel: liveCell?.route_label ?? p.route_label,
        routeTier: liveCell?.route_tier ?? p.route_tier,
        routeDetail: liveCell?.route_detail ?? p.route_detail,
        onOpenRouteTrace: traceActions.get(p.pinKey),
        incidents: !showNetworkAlerts || liveCell?.health?.suppressed ? undefined : sMeta?.incidents,
        suppressAlertVisual: !showNetworkAlerts || Boolean(liveCell?.health?.suppressed),
        baselineP50Ms:
          sMeta?.baselineP50Ms ??
          (liveCell?.health?.baseline_p50_ms && liveCell.health.baseline_p50_ms > 0 ? liveCell.health.baseline_p50_ms : undefined),
        baselineMadMs:
          sMeta?.baselineMadMs ??
          (typeof liveCell?.health?.baseline_mad_ms === 'number' && liveCell.health.baseline_mad_ms >= 0
            ? liveCell.health.baseline_mad_ms
            : undefined),
        pinned: true,
        onTogglePin: () => togglePinPublicLine(p),
        onRemove: () => {
          setPinnedLines((prev) => prev.filter((x) => x.pinKey !== p.pinKey));
          if (p.source_public_id === curSrcId) {
            setSelectedLines((prev) => prev.filter((x) => x.key !== p.key));
          }
        },
        samples: (seriesMap[p.pinKey] || []).map((s: any) => ({
          ...s,
          target_id: p.public_target_id,
          target_name: displayLabel,
          protocol: p.protocol,
          family: p.family,
        })),
      });
    }

    if (curSrcId) {
      for (const line of selectedLines) {
        const dk = makePublicPinKey(curSrcId, line.key);
        if (seen.has(dk)) continue;
        seen.add(dk);
        const matched = cellByKey.get(line.key);
        const displayLabel = formatChartLineTitle(srcName, line.label);
        const pinCandidate: PublicPinnedLine = {
          ...line,
          pinKey: dk,
          source_public_id: curSrcId,
          source_alias: srcName,
          source_iata: srcIata,
          route_path: matched?.route_path,
          route_label: matched?.route_label,
          route_tier: matched?.route_tier,
          route_detail: matched?.route_detail,
        };
        const sMeta = seriesMetaMap[dk];
        out.push({
          key: dk,
          label: displayLabel,
          sourceHostId: curSrcId,
          sourceHostName: srcName,
          sourceIATA: srcIata,
          targetName: line.label,
          targetIATA: matched?.iata ?? line.iata,
          protocol: line.protocol,
          family: line.family,
          routePath: matched?.route_path,
          routeLabel: matched?.route_label,
          routeTier: matched?.route_tier,
          routeDetail: matched?.route_detail,
          onOpenRouteTrace: traceActions.get(dk),
          incidents: !showNetworkAlerts || matched?.health?.suppressed ? undefined : sMeta?.incidents,
          suppressAlertVisual: !showNetworkAlerts || Boolean(matched?.health?.suppressed),
          baselineP50Ms:
            sMeta?.baselineP50Ms ??
            (matched?.health?.baseline_p50_ms && matched.health.baseline_p50_ms > 0 ? matched.health.baseline_p50_ms : undefined),
          baselineMadMs:
            sMeta?.baselineMadMs ??
            (typeof matched?.health?.baseline_mad_ms === 'number' && matched.health.baseline_mad_ms >= 0
              ? matched.health.baseline_mad_ms
              : undefined),
          pinned: false,
          onTogglePin: allowCompare ? () => togglePinPublicLine(pinCandidate) : undefined,
          onRemove: () => setSelectedLines((prev) => prev.filter((x) => x.key !== line.key)),
          samples: (seriesMap[dk] || []).map((s: any) => ({
            ...s,
            target_id: line.public_target_id,
            target_name: displayLabel,
            protocol: line.protocol,
            family: line.family,
          })),
        });
      }
    }

    const crossMeta = buildCrossSourceMeta(out.map((item) => item.sourceHostId));
    return out.map((item) => ({
      ...item,
      crossSourceMode: crossMeta.isCrossSource,
      sourceAccentColor: item.sourceHostId ? crossMeta.colorBySourceId.get(item.sourceHostId) : undefined,
    }));
  }, [
    pinnedLines,
    selectedLines,
    seriesMap,
    seriesMetaMap,
    cellByKey,
    activeNet?.source_alias,
    activeNet?.source_public_id,
    activeNet?.source_iata,
    allowCompare,
    showNetworkAlerts,
    togglePinPublicLine,
    traceActions,
  ]);

  const publicChinaCrossSource = useMemo(
    () => buildCrossSourceMeta(smokePingLines.map((l) => l.sourceHostId)),
    [smokePingLines]
  );

  const selectedSourceMeta = useMemo(
    () => networkSources.find((n: any) => n?.source_public_id === selectedSourcePubId) || null,
    [networkSources, selectedSourcePubId]
  );
  const selectedHostMeta = useMemo(
    () => hosts.find((h: any) => h?.public_id === selectedSourcePubId) || null,
    [hosts, selectedSourcePubId]
  );

  const activeNetMatchesSource = Boolean(
    activeNet && (!selectedSourcePubId || activeNet.source_public_id === selectedSourcePubId)
  );
  const sourceLabel =
    (activeNetMatchesSource ? activeNet?.source_alias : '') ||
    selectedSourceMeta?.source_alias ||
    selectedHostMeta?.alias ||
    '';

  const geoSource = useMemo(() => {
    const id = (activeNetMatchesSource ? activeNet?.source_public_id : '') || selectedSourcePubId || undefined;
    if (!sourceLabel) return undefined;
    const pickCoord = (latRaw: unknown, lonRaw: unknown): [number, number] | null => {
      const lat = Number(latRaw ?? 0);
      const lon = Number(lonRaw ?? 0);
      if (Number.isFinite(lat) && Number.isFinite(lon) && (lat !== 0 || lon !== 0)) {
        return [lat, lon];
      }
      return null;
    };
    const coord =
      (activeNetMatchesSource ? pickCoord(activeNet?.source_lat, activeNet?.source_lon) : null) ||
      pickCoord(selectedSourceMeta?.source_lat, selectedSourceMeta?.source_lon) ||
      pickCoord(selectedHostMeta?.lat, selectedHostMeta?.lon) ||
      [0, 0];
    const iata =
      (activeNetMatchesSource ? activeNet?.source_iata : '') ||
      selectedSourceMeta?.source_iata ||
      selectedHostMeta?.iata ||
      undefined;
    return {
      id,
      name: sourceLabel,
      iata: iata ? String(iata).trim().toUpperCase() || undefined : undefined,
      lat: coord[0],
      lon: coord[1],
    };
  }, [activeNetMatchesSource, activeNet, selectedSourceMeta, selectedHostMeta, sourceLabel, selectedSourcePubId]);

  const chinaRouteRecords = useMemo(() => {
    const records = new Map<string, ChinaRouteRecord>();
    if (!activeNetMatchesSource) return records;
    for (const cell of chinaCells) {
      const key = makePublicPinKey(selectedSourcePubId, cell.key);
      const p50 = cell.p50_ms > 0 ? cell.p50_ms : cell.mean_ms || 0;
      records.set(key, { key, family: cell.family, protocol: cell.protocol, iata: cell.iata, isp: cell.isp,
        metricMs: metricStat === 'p95' ? cell.p95_ms || 0 : metricStat === 'max' ? cell.max_ms || 0 : p50,
        sampleCount: cell.sample_count || 0, status: cell.status, p50Ms: p50, p95Ms: cell.p95_ms, maxMs: cell.max_ms, lossPct: cell.loss_pct || 0,
        routeLabel: cell.route_label, routeDetail: cell.route_detail, routeTier: cell.route_tier,
        hopCount: cell.hop_count, traceSuccess: Boolean(cell.route_label), waypoints: cell.route_waypoints,
        live: cell.live, health: showNetworkAlerts ? cell.health : undefined });
    }
    return records;
  }, [activeNetMatchesSource, chinaCells, selectedSourcePubId, metricStat, showNetworkAlerts]);
  const chinaCatalog = useMemo(() => geoSource?.id ? { source: { ...geoSource, id: geoSource.id },
    routes: Array.from(chinaRouteRecords.values()) } : undefined, [geoSource, chinaRouteRecords]);
  const [hiddenChinaLines, setHiddenChinaLines] = useState<ReadonlySet<string>>(() => new Set());
  const chinaChartRoutes = useMemo(() => smokePingLines.map(line => ({
    key: line.key, sourceHostId: line.sourceHostId, sourceAccentColor: line.crossSourceMode ? line.sourceAccentColor : undefined, onRemove: line.onRemove,
    onOpenRouteTrace: line.onOpenRouteTrace,
    hidden: chinaChartMode === 'overlay' && hiddenChinaLines.has(line.key),
  })), [smokePingLines, chinaChartMode, hiddenChinaLines]);
  const analysisLines = useMemo(() => chinaTrace ? [
    ...chinaChartRoutes.map(line => ({ ...line, hidden: true })),
    { key: traceKey, sourceHostId: chinaTrace.publicSourceId, onOpenRouteTrace: traceActions.get(traceKey) },
  ] : chinaChartRoutes, [chinaTrace, traceKey, traceActions, chinaChartRoutes]);
  const chinaAnalysisRoutes = useChinaRouteSelection(analysisLines, chinaCatalog);

  const publicGlobalSourcePicker = useMemo(() => {
    const hostByPubId = new Map<string, any>();
    for (const h of hosts) {
      if (h?.public_id) hostByPubId.set(h.public_id, h);
    }
    return {
      availableSources: globalSources.map((n: any) => {
        const pid = String(n.source_public_id || '');
        const hm = hostByPubId.get(pid);
        return {
          id: pid,
          name: String(n.source_alias || hm?.alias || pid),
          countryCode: n.source_country_code || hm?.country_code, region: n.source_region || hm?.region,
          iata: String(n.source_iata || hm?.iata || '').trim().toUpperCase() || undefined,
          lat: Number(n.source_lat ?? hm?.lat ?? 0) || undefined,
          lon: Number(n.source_lon ?? hm?.lon ?? 0) || undefined,
          worst_state: showNetworkAlerts ? (n.worst_state as LinkHealthState | undefined) : undefined,
          alert_count: showNetworkAlerts && typeof n.alert_count === 'number' ? n.alert_count : undefined,
          hasChinaNet: cfg.show_network_tab !== false && chinaSourceIdSet.has(pid),
        };
      }),
      activeSourceId: selectedSourcePubId,
      onSelectSource: (nextPubId: string) => {
        pickSourceManually(nextPubId);
      },
    };
  }, [globalSources, hosts, selectedSourcePubId, pickSourceManually, showNetworkAlerts, cfg.show_network_tab, chinaSourceIdSet]);

  const geoTargets: GeoNodePoint[] = useMemo(() => {
    const groupMap = new Map<string, GeoNodePoint[]>();
    const order: string[] = [];
    for (let idx = 0; idx < sortedGlobalTargets.length; idx++) {
      const t: any = sortedGlobalTargets[idx];
      const iataKey = (t.iata || '').trim().toUpperCase();
      const cityKey = (t.city || '').trim();
      const coordKey = `${Number(t.lat || 0).toFixed(2)},${Number(t.lon || 0).toFixed(2)}`;
      const pubId = t.public_target_id;
      const groupKey = iataKey || cityKey || (hasGlobeCoordinates(t) ? coordKey : pubId);
      const pt: GeoNodePoint = {
        id: pubId,
        targetId: pubId,
        targetHostId: t.peer_public_id,
        traceFamilies: recordedFamilies(traceIndex, t.peer_public_id),
        hasChinaISP: isChinaPoint(t),
        name: t.target_name || '目标节点',
        iata: t.iata,
        region: t.region,
        protocol: t.protocol,
        family: t.family,
        lat: t.lat,
        lon: t.lon,
        p50Ms: t.p50_ms > 0 ? t.p50_ms : t.mean_ms,
        p95Ms: t.p95_ms,
        meanMs: t.mean_ms,
        maxMs: t.max_ms,
        metricMs: pickMetric(t),
        lossPct: t.loss_pct,
        routeMode: t.route_mode,
        status: t.status,
        live: t.live,
        health: showNetworkAlerts ? t.health : undefined,
      };
      const bucket = groupMap.get(groupKey);
      if (bucket) {
        bucket.push(pt);
      } else {
        groupMap.set(groupKey, [pt]);
        order.push(groupKey);
      }
    }
    return order.map((gk) => {
      const members = groupMap.get(gk)!;
      const primary = members[0];
      if (members.length >= 2) {
        return { ...primary, clusterTargets: members, hasChinaISP: members.some(item => item.hasChinaISP) };
      }
      return primary;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sortedGlobalTargets, metricStat, showNetworkAlerts, traceIndex]);

  const observationTargets = useMemo(() => publicObservationTargets(sortedGlobalTargets), [sortedGlobalTargets]);
  const peerLines = observationTargets.get(globalPeer);
  const activeLine = peerLines?.find(t => t.family === globalFamily && t.public_target_id === selectedGlobalGeoId)
    ?? peerLines?.find(t => t.family === globalFamily) ?? peerLines?.[0];
  const selectedGlobalFocusKeys = useMemo(() => globalPeer
    ? peerLines?.map(buildPublicGlobalTargetKey) ?? null : groupFocusKeys, [globalPeer, peerLines, groupFocusKeys]);
  const selectedGlobalFocusLabel = globalPeer ? activeLine?.target_name || '' : groupFocusLabel;
  const selectPeer = useCallback((key: string, preferredId?: string) => {
    const lines = observationTargets.get(key);
    if (!lines || !activeNetMatchesSource) return;
    const line = lines.find(t => t.public_target_id === preferredId)
      ?? lines.find(t => t.family === globalFamily) ?? lines[0];
    const families = recordedFamilies(traceIndex, key);
    const keep = activeTrace?.publicPeerId && (families.find(f => f === activeTrace.family) || families[0]);
    setTraceKey(keep ? publicRouteKey(selectedSourcePubId, key, keep) : '');
    setGlobalPeer(key);
    setGlobalFamily(line.family === 'ipv6' ? 'ipv6' : 'ipv4');
    setFocusRegion('GLOBAL');
    setSelectedGlobalGeoId(line.public_target_id || '');
    setSelectedGlobalFocusKeys(null);
    setSelectedGlobalFocusLabel('');
    setPublicChartOpen(true);
    setGlobalViewMode('globe');
    setLockSourceNonce(n => n + 1);
  }, [observationTargets, activeNetMatchesSource, globalFamily, activeTrace, traceIndex, selectedSourcePubId]);

  const inspectPublicTarget = useCallback((point: GeoNodePoint) => {
    selectPeer(point.targetHostId || point.id, point.id);
  }, [selectPeer]);

  const clearGlobalGeoFocus = useCallback(() => {
    setTraceKey('');
    setGlobalPeer('');
    setSelectedGlobalGeoId('');
    setSelectedGlobalFocusKeys(null);
    setSelectedGlobalFocusLabel('');
  }, []);

  const openPublicRoute = useCallback((peer: string, family: GlobalTraceFamily) => {
    const key = publicRouteKey(selectedSourcePubId, peer, family);
    if (!traceLinks.has(key)) return;
    if (globalPeer !== peer) selectPeer(peer);
    setTraceKey(key);
  }, [selectedSourcePubId, traceLinks, globalPeer, selectPeer]);

  const inspectPublicRoute = useCallback((point: GeoNodePoint) => {
    const families = recordedFamilies(traceIndex, point.targetHostId);
    if (!point.targetHostId || !families.length) return;
    openPublicRoute(point.targetHostId, families.includes(globalFamily) ? globalFamily : families[0]);
  }, [traceIndex, globalFamily, openPublicRoute]);

  // 游客端全球视图共因聚合态势条（严格脱敏：仅消费 public_target_id / 脱敏 label / iata）
  const { publicGlobalHealthGroups, publicGlobalMemberMetaMap } = useMemo(() => {
    if (!showNetworkAlerts) {
      return { publicGlobalHealthGroups: [] as HealthGroupItem[], publicGlobalMemberMetaMap: {} as Record<string, LinkHealthGroupMemberMeta> };
    }
    const rawGroups: HealthGroupItem[] = Array.isArray(activeNet?.health_groups)
      ? activeNet.health_groups
      : [];
    const idSet = new Set<string>();
    const metaMap: Record<string, LinkHealthGroupMemberMeta> = {};
    for (const t of sortedGlobalTargets) {
      const pid = String(t?.public_target_id || '').trim();
      if (!pid) continue;
      idSet.add(pid);
      if (!metaMap[pid]) {
        metaMap[pid] = {
          iata: t.iata ? String(t.iata).toUpperCase() : undefined,
          liveP50Ms: t.live?.p50_ms > 0 ? t.live.p50_ms : undefined,
          baselineP50Ms: t.health?.baseline_p50_ms > 0 ? t.health.baseline_p50_ms : undefined,
        };
      }
    }
    const groups = rawGroups.filter((g) => {
      if (!g) return false;
      if (g.scope === 'route' || g.scope === 'isp') return false;
      return Array.isArray(g.members) && g.members.some((id) => idSet.has(id));
    });
    return { publicGlobalHealthGroups: groups, publicGlobalMemberMetaMap: metaMap };
  }, [showNetworkAlerts, activeNet?.health_groups, sortedGlobalTargets]);

  const publicSelectedGlobalMemberIds = useMemo(() => {
    const s = new Set<string>();
    if (selectedGlobalFocusKeys && selectedGlobalFocusKeys.length > 0) {
      for (const k of selectedGlobalFocusKeys) {
        const pid = String(k.split('|')[0] || '').trim();
        if (pid) s.add(pid);
      }
    }
    return s;
  }, [selectedGlobalFocusKeys]);

  const matchPublicGlobalGroupTargets = useCallback(
    (members: readonly string[] | undefined, group: HealthGroupItem) => {
      const memberSet = new Set(members || []);
      if (memberSet.size === 0) return [];
      const base = sortedGlobalTargets.filter((t: any) =>
        memberSet.has(String(t?.public_target_id || ''))
      );
      if (base.length === 0) return [];
      const wantFam = group.family ? String(group.family).trim().toLowerCase() : '';
      const wantProto = group.protocol ? String(group.protocol).trim().toLowerCase() : '';
      if (wantFam || wantProto) {
        const strict = base.filter((t: any) => {
          if (wantFam && String(t?.family || 'ipv4').trim().toLowerCase() !== wantFam) return false;
          if (wantProto && String(t?.protocol || '').trim().toLowerCase() !== wantProto) return false;
          return true;
        });
        if (strict.length > 0) return strict;
        if (wantFam) {
          const byFam = base.filter(
            (t: any) => String(t?.family || 'ipv4').trim().toLowerCase() === wantFam
          );
          if (byFam.length > 0) return byFam;
        }
        if (wantProto) {
          const byProto = base.filter(
            (t: any) => String(t?.protocol || '').trim().toLowerCase() === wantProto
          );
          if (byProto.length > 0) return byProto;
        }
      }
      return base;
    },
    [sortedGlobalTargets]
  );

  const handleFocusPublicGlobalGroup = useCallback(
    (group: HealthGroupItem) => {
      const matched = matchPublicGlobalGroupTargets(group.members, group);
      if (matched.length === 0) return;
      const first = matched[0];
      const pid = first.public_target_id;
      setTraceKey('');
      setGlobalPeer('');
      const keys = Array.from(new Set(matched.map(buildPublicGlobalTargetKey)));
      setSelectedGlobalGeoId(pid);
      setLockSourceNonce(n => n + 1);
      setFocusRegion('GLOBAL');
      setSelectedGlobalFocusKeys(keys);
      setPublicChartOpen(true);
      setGlobalViewMode('globe');
      setSelectedGlobalFocusLabel(String(group.label || group.key || first.iata || '异常链路'));
    },
    [matchPublicGlobalGroupTargets]
  );

  const handleComparePublicGlobalGroup = useCallback(
    (members: string[], group: HealthGroupItem) => {
      const matched = matchPublicGlobalGroupTargets(members, group);
      if (matched.length === 0) return;
      const keys = Array.from(new Set(matched.map(buildPublicGlobalTargetKey)));
      setTraceKey('');
      setGlobalPeer('');
      setSelectedGlobalGeoId(matched[0].public_target_id);
      setLockSourceNonce(n => n + 1);
      setFocusRegion('GLOBAL');
      setSelectedGlobalFocusKeys(keys);
      setPublicChartOpen(true);
      setGlobalViewMode('globe');
      setSelectedGlobalFocusLabel(String(group.label || group.key || '异常链路'));
    },
    [matchPublicGlobalGroupTargets]
  );

  const networkError = isNetworkTabActive && !!selectedSourcePubId && failedSource === selectedSourcePubId;
  const hasAnyGlobeCoord = useMemo(
    () =>
      globalSources.length > 0 ||
      hosts.some(
        (h) =>
          typeof h?.lat === 'number' &&
          typeof h?.lon === 'number' &&
          Number.isFinite(h.lat) &&
          Number.isFinite(h.lon) &&
          (h.lat !== 0 || h.lon !== 0)
      ),
    [globalSources.length, hosts]
  );
  const effectiveGlobalViewMode: PublicGlobalViewMode = hasAnyGlobeCoord ? globalViewMode : 'list';

  const globalTrace = tab === 'global' && activeTrace?.publicPeerId === globalPeer ? activeTrace : undefined;
  const recorded = recordedFamilies(traceIndex, globalPeer);
  const openCurrentRoute = recorded.length ? () => openPublicRoute(globalPeer,
    recorded.includes(globalFamily) ? globalFamily : recorded[0]) : undefined;
  // 只按当前授权的源、城市、运营商和协议切换。跨源固定时不借用当前源的同名线路。
  const familyKeys = chinaTrace?.china ? chinaTraceFamilies(chinaTraceChoices, chinaTrace.china)
    : new Map<GlobalTraceFamily, string>();
  if (activeTrace) {
    if (globalTrace) {
      for (const f of recorded) familyKeys.set(f, publicRouteKey(selectedSourcePubId, globalPeer, f));
    }
    familyKeys.set(activeTrace.family, traceKey);
  }
  const routePanel = activeTrace && (
    <RetryableLazy key={traceKey} loader={loadRouteHistoryPanel} errorLabel="逐跳路由加载失败" minHeight={160}
      fallback={<LoadingPill label="正在加载逐跳路由…" />}
      props={{
        ...activeTrace, kind: 'public' as const, cursor: traceCursor, onCursorChange: setTraceCursor,
        familyPicker: (
          <SegmentedControl size="xs" mono aria-label="公开路由地址族" value={activeTrace.family}
            options={(['ipv4','ipv6'] as const).filter(f => familyKeys.has(f)).map(f => ({
              value: f, label: f === 'ipv4' ? 'IPv4' : 'IPv6',
            }))}
            onChange={f => traceActions.get(familyKeys.get(f) ?? '')?.()} />
        ),
        onUnavailable: () => {
          closeTrace();
          setNetCache(prev => disableUnavailablePublicTrace(prev, tab, activeTrace));
          if (activeTrace.publicSourceId === selectedSourcePubId) void loadActiveNetwork(selectedSourcePubId);
        },
      }} />
  );
  const publicEndpoints = (
    <ObservationBar picker={publicGlobalSourcePicker} targets={observationTargets} targetKey={globalPeer}
      history={traceIndex} loading={netLoading && !activeNetMatchesSource} failed={networkError}
      onPick={selectPeer} onTrace={openPublicRoute} traceFamily={globalTrace?.family || globalFamily} showingTrace={!!globalTrace} />
  );
  const tabs: PublicOverview['tabs'] = [];
  if (hasGlobalOverview) tabs.push({ value: 'global', label: '全球网络', icon: isMobile ? undefined : <Globe /> });
  if (hasChinaNetwork) tabs.push({ value: 'china', label: '中国四网', icon: isMobile ? undefined : <Grid3X3 /> });
  const stats = tab === 'china' ? `${chinaSources.length} 个四网观测源`
    : hosts.length ? `${nodeStatus}${globalSources.length ? ` · ${globalSources.length} 个观测源` : ''}`
    : `${globalSources.length} 个公开观测源`;

  return {
    tabs, stats,
    layout: 'hm-globe-page',
    failedView: networkError ? '当前观测源' : '',
    hasSnapshot: !!activeNet,
    retry: () => loadActiveNetwork(selectedSourcePubId, !activeNet),
    content: (
      <>
        {/* 全球网络共用全网与单源控件，观测目标和历史只取公开投影。 */}
        {tab === 'global' && hasGlobalOverview && (
          <div className="space-y-5 min-w-0">
            <PublicGlobalNetworkSection
              isMobile={isMobile}
              viewMode={effectiveGlobalViewMode}
              onChangeViewMode={setGlobalViewMode}
              focusRegion={focusRegion}
              onChangeFocusRegion={setFocusRegion}
              metricStat={metricStat}
              globalBackbonePreview={globalBackbonePreview}
              onPreviewModeChange={setGlobalBackbonePreview}
              onChartInteraction={holdGlobalChartView}
              selectedGlobalGeoId={globalTrace ? peerLines?.find(t => t.family === globalTrace.family)?.public_target_id || ''
                : globalPeer ? activeLine?.public_target_id || '' : selectedGlobalGeoId}
              routePanel={tab === 'global' && routePanel} onOpenRoute={openCurrentRoute} closeTrace={closeTrace}
              endpoints={publicEndpoints}
              family={globalFamily} onFamilyChange={setGlobalFamily} onInspectTrace={inspectPublicRoute}
              missingPeer={!!globalPeer && !peerLines}
              failed={networkError} onRetry={() => loadActiveNetwork(selectedSourcePubId, true)}
              canShowChinaPoints={canShowChinaPoints} showChinaPoints={showChinaPoints}
              onToggleChinaPoints={visible => {
                setShowChinaPoints(visible);
                if (!visible && activeLine && isChinaPoint(activeLine)) {
                  clearGlobalGeoFocus();
                  setPublicChartOpen(false);
                }
              }}
              selectedGlobalFocusKeys={selectedGlobalFocusKeys}
              selectedGlobalFocusLabel={selectedGlobalFocusLabel}
              onClearGlobalGeoFocus={clearGlobalGeoFocus}
              sourcePublicId={selectedSourcePubId}
              sourceLabel={sourceLabel}
              geoSource={geoSource}
              geoTargets={geoTargets}
              backbone={((activeNet?.backbone ?? data?.backbone) as BackboneTopologyData | undefined) ?? undefined}
              metricLabel={metricLabel}
              lightTheme={lightTheme}
              publicGlobalSourcePicker={publicGlobalSourcePicker}
              lockSourceNonce={lockSourceNonce}
              onUnlockSource={handleUnlockGlobalSource}
              sortedGlobalTargets={sortedGlobalTargets}
              traceActions={traceActions}
              hasGlobalNetwork={hasGlobalNetwork}
              netLoading={netLoading}
              hosts={hosts}
              globalSources={globalSources}
              hostTelemetry={publicHostTelemetry}
              globalSourceIdSet={globalSourceIdSet}
              chinaSourceIdSet={chinaSourceIdSet}
              onSelectGlobalSourceFromList={handleSelectGlobalSourceFromList}
              onJumpChinaNode={hasChinaNetwork ? jumpToChinaNode : undefined}
              showNetworkAlerts={showNetworkAlerts}
              publicGlobalHealthGroups={publicGlobalHealthGroups}
              publicGlobalMemberMetaMap={publicGlobalMemberMetaMap}
              publicSelectedGlobalMemberIds={publicSelectedGlobalMemberIds}
              onFocusGlobalGroup={handleFocusPublicGlobalGroup}
              onCompareGlobalGroup={handleComparePublicGlobalGroup}
              chartOpen={publicChartOpen}
              onChartOpenChange={setPublicChartOpen}
              onInspectTarget={inspectPublicTarget}
              targetSourceId={activeNet?.source_public_id}
            />
          </div>
        )}

        {/* 2. 中国四网（桌面端全幅沉浸悬浮舞台：顶部悬浮控制与节点条、底部悬浮运营商矩阵、宽屏选中链路后地球缩放移至左侧并在右侧滑入完整趋势图；移动端保持竖排卡片） */}
        {tab === 'china' && hasChinaNetwork && (() => {
          const chinaSplitActive = (!!chinaTrace || smokePingLines.length > 0) && !chinaTrendDismissed;
          const backToChinaCharts = () => {
            if (tracingCell && !smokePingLines.length) toggleChinaCell(tracingCell);
            closeTrace();
          };
          let preferredFocusIsp: ChinaReturnISP | null = null;
          for (let i = smokePingLines.length - 1; i >= 0; i--) {
            const it = smokePingLines[i];
            if (it.sourceHostId && activeSourcePubId && it.sourceHostId !== activeSourcePubId) continue;
            const parsed = resolveChinaRouteFromLine(it);
            if (parsed && parsed.family === effectiveChinaFamily) {
              preferredFocusIsp = parsed.isp;
              break;
            }
          }
          const handleHoverPublicLine = (line: SmokePingLineItem | null) => {
            if (!line || (line.sourceHostId && activeSourcePubId && line.sourceHostId !== activeSourcePubId)) {
              setChinaChartHoveredRoute(null);
              return;
            }
            const parsed = resolveChinaRouteFromLine(line);
            setChinaChartHoveredRoute(parsed && parsed.family === effectiveChinaFamily ? parsed : null);
          };
          const handleHoverPublicLineKey = (key: string | null) => {
            if (!key) {
              setChinaChartHoveredRoute(null);
              return;
            }
            handleHoverPublicLine(smokePingLines.find((it) => it.key === key) || null);
          };
          const renderSourcePill = (n: any, compactPill: boolean, close?: () => void) => {
            const disabled = !chinaSourceIdSet.has(n.source_public_id);
            const current = !disabled && n.source_public_id === selectedSourcePubId;
            return (
              <NetworkSourcePill key={n.source_public_id} name={n.source_alias} iata={n.source_iata}
                compactPill={compactPill} disabled={disabled} multiple={orderedChinaSources.length > 1}
                isLockedActive={chinaSourceLocked && current} isAutoPlaying={!chinaSourceLocked && current}
                srcState={showNetworkAlerts ? normalizeHealthState(n.worst_state) : 'healthy'}
                alertCnt={showNetworkAlerts ? n.alert_count : 0}
                onClick={() => { handleClickChinaSource(n.source_public_id); close?.(); }} />
            );
          };

          const desktopTopRightSlot = (
            <>
              {chinaTrendDismissed && smokePingLines.length > 0 && (
                <button
                  type="button"
                  onClick={() => setChinaTrendDismissed(false)}
                  className="inline-flex items-center gap-1.5 rounded-full border border-hm-accent/35 bg-hm-accent/10 px-2.5 py-1 text-[11px] leading-none font-medium text-hm-accent hover:bg-hm-accent/16 whitespace-nowrap shrink-0 tabular-nums transition cursor-pointer"
                >
                  <Activity className="size-3 shrink-0" />
                  <span>趋势 ({smokePingLines.length})</span>
                </button>
              )}
              {chinaHasICMP && (
                <SegmentedControl
                  size="xs"
                  mono
                  aria-label="探测协议"
                  value={chinaProto}
                  onChange={v => { closeTrace(); setChinaProto(v); }}
                  options={[
                    { value: 'tcp', label: 'TCP', disabled: !chinaHasTCP && chinaHasICMP },
                    { value: 'icmp', label: 'ICMP', disabled: !chinaHasICMP && chinaHasTCP },
                  ]}
                />
              )}
              <SegmentedControl
                size="xs"
                mono
                aria-label="统计口径"
                value={metricStat}
                onChange={setMetricStat}
                options={[
                  { value: 'p50', label: 'P50' },
                  { value: 'p95', label: 'P95' },
                  { value: 'max', label: 'MAX' },
                ]}
              />
            </>
          );

          const desktopSourceDock = (
            <GroupedSourceDock groups={groupedChinaSources} count={orderedChinaSources.length} currentSourceId={selectedSourcePubId}
              renderPill={(n, close) => renderSourcePill(n, true, close)} />
          );

          const renderTrendBody = () => (
            chinaChartMode === 'overlay' ? (
              <RetryableLazy key="overlay"
                loader={loadChinaISPOverlayChart}
                errorLabel="叠加折线图引擎加载失败，请检查网络后重试"
                minHeight={isMobile ? 240 : 340}
                fallback={
                  <ChartLoadingSkeleton
                    height={isMobile ? 240 : 340}
                    label="正在加载叠加折线图…"
                  />
                }
                props={{
                  lines: smokePingLines,
                  fromMs: seriesWindow.fromMs,
                  toMs: seriesWindow.toMs,
                  metricStat,
                  lightTheme,
                  fullscreenTitle: `四网延迟同屏叠加对比（${customSeriesWindow ? '自定义' : `${seriesRangeHours}h`}）`,
                  fullscreenSubtitle: publicChinaCrossSource.isCrossSource
                    ? `跨源同屏对比 · ${publicChinaCrossSource.sourceCount} 台节点 · ${smokePingLines.length} 条曲线`
                    : sourceLabel || undefined,
                  onTimeRangeSelect: (f: number, t: number) =>
                    setCustomSeriesWindow({ fromMs: f, toMs: t }),
                  onHoverLineKey: handleHoverPublicLineKey,
                  onHiddenKeysChange: setHiddenChinaLines,
                }}
              />
            ) : (
              <RetryableLazy key="smokeping"
                loader={loadSmokePingChart}
                errorLabel="延迟趋势图引擎加载失败，请检查网络后重试"
                minHeight={isMobile ? 220 : 240}
                fallback={
                  <ChartLoadingSkeleton
                    height={isMobile ? 220 : 240}
                    label="正在加载趋势图表引擎…"
                  />
                }
                props={{
                  lines: smokePingLines,
                  fromMs: seriesWindow.fromMs,
                  toMs: seriesWindow.toMs,
                  metricStat,
                  loading: seriesLoading,
                  onTimeRangeSelect: (f: number, t: number) => setCustomSeriesWindow({ fromMs: f, toMs: t }),
                  onHoverLine: handleHoverPublicLine,
                }}
              />
            )
          );

          const trendMeta = (
            <>
              <StatusPill tone="neutral" className="font-mono">
                {publicChinaCrossSource.isCrossSource
                  ? `${publicChinaCrossSource.sourceCount} 节点 · ${smokePingLines.length} 条`
                  : `${smokePingLines.length} 条曲线`}
              </StatusPill>
              {pinnedLines.length > 0 && (
                <StatusPill tone="info" className="gap-1.5">
                  <Pin className="w-3 h-3 fill-current shrink-0" />
                  <span>已固定 {pinnedLines.length} 条</span>
                  <button
                    type="button"
                    onClick={() => setPinnedLines([])}
                    className="ml-0.5 text-[var(--hm-muted)] hover:text-hm-error transition-colors cursor-pointer"
                    title="清空全部临时固定图表"
                    aria-label="清空全部临时固定图表"
                  >
                    <X className="w-3 h-3" />
                  </button>
                </StatusPill>
              )}
              {publicChinaCrossSource.isCrossSource && (
                <div className="hidden sm:flex flex-wrap items-center gap-1.5 text-[11px]">
                  {Array.from(publicChinaCrossSource.colorBySourceId.entries()).map(([sid, col]) => {
                    const matched = smokePingLines.find((x) => x.sourceHostId === sid);
                    return (
                      <span
                        key={sid}
                        className="inline-flex items-center gap-1 px-2 py-0.5 leading-4 rounded-full border text-[10.5px] font-medium whitespace-nowrap"
                        style={{ borderColor: `${col}55`, backgroundColor: `${col}14`, color: col }}
                      >
                        <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ backgroundColor: col }} />
                        <span className="truncate max-w-[150px]">{matched?.sourceHostName || sid}</span>
                        {matched?.sourceIATA && (
                          <span className="font-mono text-[9.5px] opacity-80">{matched.sourceIATA}</span>
                        )}
                      </span>
                    );
                  })}
                </div>
              )}
              {seriesError && <StatusPill tone="warn">{seriesError}</StatusPill>}
              {seriesLoading && <LoadingPill inline compact label="加载中" />}
            </>
          );

          const trendActions = (
            <>
              {customSeriesWindow && (
                <GlassButton
                  size="sm"
                  onClick={() => setCustomSeriesWindow(null)}
                  title="点击恢复相对时间范围"
                  className="!h-7 !px-2.5 font-mono text-[11px]"
                >
                  {new Date(customSeriesWindow.fromMs).toLocaleTimeString('zh-CN', { hour12: false, hour: '2-digit', minute: '2-digit' })}
                  {' ~ '}
                  {new Date(customSeriesWindow.toMs).toLocaleTimeString('zh-CN', { hour12: false, hour: '2-digit', minute: '2-digit' })}
                  {' · 还原'}
                </GlassButton>
              )}
              <SegmentedControl
                size="xs"
                mono
                aria-label="趋势时间范围"
                value={customSeriesWindow ? '' : String(seriesRangeHours)}
                onChange={(v) => {
                  setCustomSeriesWindow(null);
                  setSeriesRangeHours(Number(v));
                }}
                options={[
                  { value: '1', label: '1h' },
                  { value: '6', label: '6h' },
                  { value: '24', label: '24h' },
                ]}
              />
            </>
          );
          const renderPanel = (split?: ChinaISPStageTrendPanelContext) => (
            <ChinaLinkPanel split={split} stackedRef={publicChinaTrendRef} title="链路质量分析"
              mode={chinaChartMode} onMode={setChinaChartMode} meta={trendMeta} actions={trendActions} lines={smokePingLines}
              hidden={hiddenChinaLines}
              trace={chinaTrace?.china && { current: chinaTrace.china, targets: chinaTraceChoices,
                onSelect: key => traceActions.get(key)?.(), panel: routePanel }}
              onClose={handleClosePublicChinaTrend} onBack={backToChinaCharts}>
              {renderTrendBody()}
            </ChinaLinkPanel>
          );

          return (
            <div className={isMobile ? 'space-y-4 min-w-0' : 'space-y-3 min-w-0'}>
              {orderedChinaSources.length > 0 && !chinaSourceIdSet.has(selectedSourcePubId) ? (
                <ChinaMatrixSkeleton
                  label={netLoading ? '正在加载观测节点四网数据…' : '正在获取四网监控数据…'}
                />
              ) : orderedChinaSources.length === 0 ? (
                <div className="hm-card p-12 text-center space-y-3 text-xs text-[var(--hm-muted)]">
                  {!isMobile && desktopSourceDock && <div className="max-w-4xl mx-auto mb-4">{desktopSourceDock}</div>}
                  <div>暂无已配置并公开的四网回程观测源</div>
                  {hasGlobalOverview && (
                    <GlassButton
                      size="md"
                      material="tinted"
                      onClick={() => setTab('global')}
                      className="hm-primary"
                    >
                      切换查看全球网络
                    </GlassButton>
                  )}
                </div>
              ) : (
                <PublicChinaIspSection
                  isMobile={isMobile}
                  rotationEnabled={tab === 'china' && Boolean(activeNet) && !activeTrace}
                  selectedSourcePubId={selectedSourcePubId}
                  chinaProto={chinaProto}
                  effectiveChinaFamily={effectiveChinaFamily}
                  onSwitchFamily={handleSwitchPublicChinaFamily}
                  publicChinaFamilyStats={publicChinaFamilyStats}
                  availablePublicChinaIsps={availablePublicChinaIsps}
                  publicIspHealthMap={publicIspHealthMap}
                  activeChinaCells={activeChinaCells}
                  traceActions={traceActions}
                  routeRecords={chinaRouteRecords}
                  analysisRoutes={chinaAnalysisRoutes}
                  activeNet={activeNet}
                  selectedLines={selectedLines}
                  pinnedLines={pinnedLines}
                  metricStat={metricStat}
                  metricLabel={metricLabel}
                  chinaGlobeSource={geoSource}
                  sourceMarkers={publicChinaMarkers}
                  onPickSource={lockChinaSource}
                  onClearSource={resumeChinaTour}
                  tourRequest={chinaTourRequest}
                  netLoading={netLoading || !activeNet}
                  onToggleChinaCell={toggleChinaCell}
                  onClearSelectedLines={handleClearSelectedLines}
                  onCompareGroup={handleComparePublicChinaGroup}
                  showNetworkAlerts={showNetworkAlerts}
                  allowSourceCycle={!chinaSourceLocked && !chinaSplitActive && selectedLines.length === 0}
                  onAdvanceSourceCycle={nextChinaTourId ? handleAdvanceChinaSourceCycle : undefined}
                  desktopTopRightSlot={desktopTopRightSlot}
                  desktopSourceDock={desktopSourceDock}
                  splitActive={chinaSplitActive}
                  tracingIsp={tracingCell?.isp} preferredFocusIsp={tracingCell?.isp || preferredFocusIsp}
                  externalHoveredRoute={chinaSplitActive ? chinaChartHoveredRoute : null}
                  splitTrendPanel={chinaSplitActive && renderPanel}
                  belowTrendPanel={chinaSplitActive && renderPanel()}
                />
              )}
            </div>
          );
        })()}
      </>
    ),
  };
}
