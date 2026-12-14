import { createPortal } from 'react-dom';
import { useChinaRouteSelection } from '../hooks/useChinaRouteSelection';
import type { ChinaRouteRecord, ChinaChartRoute } from '../utils/chinaRouteSelection';
import { chinaPointMatcher, isChinaISPTarget, validProbeAddress } from '../utils/chinaTargets';
import { chinaCity, chinaCityFromName } from '../utils/chinaCities';
import { GlobePlaybackButton } from '../components/GlobePlaybackButton';
import { GlobalMapToolbar, GlobeToolbar } from '../components/GlobeToolbar';
import { ObservationBar } from '../components/network/ObservationBar';
import { ChinaLinkPanel } from '../components/network/ChinaLinkPanel';
import { LinkDetailTabs, type LinkDetailView } from '../components/network/LinkDetailTabs';
import {
  inspectGeoLine, lineKey, observationTargets, observedFamilyLine, pickObservationLine,
  recordedFamilies, reverseObservation, targetNodeKey, type GeoInspectState, type TraceFamilyIndex,
} from '../utils/networkObservation';
import {
  chinaTraceFamilies, traceLinkForTarget, type TraceCursor, type TraceLink, type ChinaTraceTarget, type NetTraceRecordItem,
} from '../utils/networkTraceHistory';
import { GlobalGlobeStage } from '../components/GlobalGlobeStage';
import { GroupedSourceDock, NetworkSourcePill } from '../components/GroupedSourceDock';
import { MeshSyncForm } from '../components/MeshSyncForm';
import { ProbeCapacityCard, ProbeTimingLine, TemplateEstimate } from '../components/network/ProbeSchedule';
import React, { Suspense, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import { lazyWithRetry as lazy } from '../components/ErrorBoundary';
import {
  Activity,
  Waypoints,
  Plus,
  Pencil,
  Trash2,
  AlertTriangle,
  X,
  ArrowRight,
  ListOrdered,
  Zap,
  ChevronDown,
  ChevronUp,
  Search,
  Pin,
  ArrowDownUp,
} from 'lucide-react';
import {
  apiFetch,
  fmtLatency,
  fmtMs,
  isProbeTimeout,
  latencyColor,
} from '../api';
import type {
  GeoHostTelemetry,
  GeoNodePoint,
  WorldGeoMapProps,
  WorldGeoSourcePickerConfig,
} from '../components/WorldGeoMap';
import { useLiveFleet } from '../utils/fleetStore';
import type { GlobeRegionKey } from '../utils/globeMath';
import {
  hasGlobeCoordinates,
  pickDefaultSource,
} from '../utils/continents';
import { SelectDropdown } from '../components/SelectDropdown';
import {
  GRAFANA_PRESETS,
  TimeRangePicker,
  TimeRangeValue,
  formatTimeRangeButtonLabel,
  timeRangeFromMs,
} from '../components/TimeRangePicker';
import { useNetworkSeries, type AdminSeriesTarget } from '../hooks/useNetworkSeries';
import type { SmokePingLineItem } from '../components/SmokePingChart';
import { groupNodesByContinent } from '../utils/continents';
import type { HistogramPinSnapshot } from '../components/LatencyHistogram';
import {
  ChartLoadingSkeleton,
  ChinaMatrixSkeleton,
  GlobeLoadingPlaceholder,
  LoadingPill,
  RankListSkeleton,
  Skeleton,
  TableRowsSkeleton,
  TopLoadingBar,
} from '../components/ui/LoadingState';
import type {
  PinnedHistogramCard,
  PinnedHistogramLineRef,
} from '../components/network/PinnedHistogramSection';
import { ChinaISPMatrix, ChinaISPMatrixCell, type ChinaISPMatrixHoverPos } from '../components/ChinaISPMatrix';
import {
  ChinaISPStage,
  type ChinaISPStageGlobeLayout,
  type ChinaISPStageTrendPanelContext,
  type ChinaISPStageTrendPanelProp,
} from '../components/ChinaISPStage';
import { ChinaIspControlStrip } from '../components/ChinaIspControlStrip';
import {
  LinkHealthButton,
  type LinkHealthGroupMemberMeta,
} from '../components/LinkHealthBanner';
import type {
  ChinaReturnISP,
  ChinaReturnRouteItem,
  ChinaReturnSource,
} from '../components/ChinaReturnGlobe';
import {
  CHINA_RETURN_ISPS,
  isChinaMainlandGatewaySource,
  isChinaReturnIspName,
} from '../utils/chinaEntry';
import { useIspRotationClock } from '../hooks/useIspRotationClock';
import { useNetworkOverview } from '../hooks/useNetworkOverview';
import {
  compareHealthState,
  effectiveAlertState,
  formatDurationSince,
  healthStateColor,
  healthStateMeta,
  isAlertState,
  isSevereState,
  pickWorstHealthState,
  useNowTick,
  type HealthGroupItem,
  type IspRotationClockState,
  type LinkHealthState,
} from '../utils/linkHealth';
import { SegmentedControl } from '../components/SegmentedControl';
import type { BandwidthPinSnapshot } from '../components/BandwidthTestCard';
import {
  GlassButton,
  GlassInput,
} from '@/components/ui/GlassPrimitives';
import { Checkbox, Switch } from '../components/ui/GlassControls';
import { StatusPill, ConfirmGlassDialog, notify } from '../components/ui/GlassSurface';
import { Sheet } from '../components/ui/Sheet';
import { NetworkHeader } from '../components/network/NetworkHeader';
import { NetworkMobileBar } from '../components/network/NetworkMobileBar';
import { useIsMobile } from '../hooks/useMediaQuery';
import {
  VIEW_PREF_KEYS,
  readPrefNumber,
  readPrefString,
  readPrefTimeRange,
  writePrefNumber,
  writePrefString,
  writePrefTimeRange,
} from '../utils/viewPrefs';
import {
  RelayRouteRuleItem,
  TransferIPFamilyOption,
  findRelayRuleForPair,
  getRuleSegmentPoliciesForPair,
} from '../utils/relayRoutes';
import {
  buildBatchDeletePreview,
  computeSelectionSummary,
  pruneSelectedIds,
  toggleIdSelection,
  toggleVisibleSelection,
} from '../utils/targetSelection';
import {
  BandwidthTestResult,
  fmtMbps,
  formatCCAlgo,
  formatRetrans,
} from '../utils/bandwidth';
import {
  formatFullRoutePath,
  formatLossPct,
  lossTextClassName,
  OVERLAY_LOSS_TIER_LABELS,
} from '../utils/networkColors';
import {
  buildCrossSourceMeta,
  buildHistogramPinKey,
  cleanTargetName,
  formatChartLineTitle,
  formatHistogramPinTitle,
  formatProtocolFamilyTag,
} from '../utils/networkLabels';

// 重量级非首屏子视图/抽屉按需懒加载拆包（大幅缩减 NetworkPage 初始 JS）
const WorldGeoMap = lazy(() =>
  import('../components/WorldGeoMap').then((m) => ({ default: m.WorldGeoMap }))
);
const ChinaReturnGlobe = lazy(() =>
  import('../components/ChinaReturnGlobe').then((m) => ({ default: m.ChinaReturnGlobe }))
);
const SmokePingChart = lazy(() =>
  import('../components/SmokePingChart').then((m) => ({ default: m.SmokePingChart }))
);
const ChinaISPOverlayChart = lazy(() =>
  import('../components/ChinaISPOverlayChart').then((m) => ({ default: m.ChinaISPOverlayChart }))
);
const LatencyHistogram = lazy(() =>
  import('../components/LatencyHistogram').then((m) => ({ default: m.LatencyHistogram }))
);
const PinnedHistogramSection = lazy(() =>
  import('../components/network/PinnedHistogramSection').then((m) => ({
    default: m.PinnedHistogramSection,
  }))
);
const RouteHistoryPanel = lazy(() =>
  import('../components/network/RouteHistoryPanel').then((m) => ({ default: m.RouteHistoryPanel }))
);
const RelaySettingsView = lazy(() =>
  import('../components/RelaySettingsView').then((m) => ({ default: m.RelaySettingsView }))
);
const BandwidthTestCard = lazy(() =>
  import('../components/BandwidthTestCard').then((m) => ({ default: m.BandwidthTestCard }))
);


interface GeoPinnedOverlayPanelProps {
  lines: SmokePingLineItem[];
  hiddenKeys: ReadonlySet<string>;
  onToggleKey: (key: string) => void;
  fromMs: number;
  toMs: number;
  metricStat: 'p50' | 'p95' | 'max';
  peakClip: number;
  onPeakClipChange: (v: number) => void;
  isMobile: boolean;
  isLightTheme: boolean;
  rangeLabelText: string;
  isCrossSource: boolean;
  sourceCount: number;
  onTimeRangeSelect: (f: number, t: number) => void;
}

const LazyGeoPinnedOverlayPanel = lazy(() =>
  Promise.all([
    import('../components/ChinaISPOverlayChart'),
    import('../components/SmokePingChart'),
    import('../components/EChart'),
    import('../components/network/CompactChartLegend'),
  ]).then(([overlayMod, spMod, echartMod, legendMod]) => {
    const { buildMultiLineOverlayChart } = overlayMod;
    const { PeakClipSlider } = spMod;
    const { EChart } = echartMod;
    const { CompactChartLegend } = legendMod;
    const Panel: React.FC<GeoPinnedOverlayPanelProps> = React.memo(({
      lines,
      hiddenKeys,
      onToggleKey,
      fromMs,
      toMs,
      metricStat,
      peakClip,
      onPeakClipChange,
      isMobile,
      isLightTheme,
      rangeLabelText,
      isCrossSource,
      sourceCount,
      onTimeRangeSelect,
    }) => {
      const chart = useMemo(
        () =>
          buildMultiLineOverlayChart({
            lines,
            hiddenKeys,
            fromMs,
            toMs,
            metricStat,
            peakClip,
            isMobile,
            isLightTheme,
          }),
        [lines, hiddenKeys, fromMs, toMs, metricStat, peakClip, isMobile, isLightTheme]
      );
      return (
        <div className="hm-chart-card p-3.5 sm:p-4 space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <CompactChartLegend
              items={chart.legendEntries}
              onToggleKey={onToggleKey}
              className="flex-1 min-w-0"
            />
            {!isMobile && (
              <div className="shrink-0">
                <PeakClipSlider
                  value={peakClip}
                  onChange={onPeakClipChange}
                  capMs={chart.clipInfo.capMs}
                  clippedCount={chart.clipInfo.clippedCount}
                />
              </div>
            )}
          </div>
          <EChart
            option={chart.option}
            height={isMobile ? 210 : 320}
            allowFullscreen
            fullscreenTitle={`全球网络延迟同屏叠加对比（${rangeLabelText}）`}
            fullscreenSubtitle={
              isCrossSource
                ? `跨源同屏对比 · ${sourceCount} 台观测源 · ${lines.length} 条曲线`
                : `${lines.length} 条固定对比曲线`
            }
            fullscreenFooter={
              <CompactChartLegend
                items={chart.legendEntries}
                onToggleKey={onToggleKey}
              />
            }
            onTimeRangeSelect={onTimeRangeSelect}
          />
          <div className="flex flex-wrap items-center justify-end gap-x-2 gap-y-1 text-[10.5px] text-[var(--hm-muted)]">
            <span>曲线同色加深 = 该时点丢包</span>
            <div className="inline-flex items-center gap-1.5 font-mono">
              {chart.lossDepthRamp.map((col, idx) => (
                <span key={idx} className="inline-flex items-center gap-1 whitespace-nowrap">
                  <span
                    className="inline-block w-2.5 h-1.5 rounded-xs"
                    style={{ backgroundColor: col }}
                  />
                  <span>{OVERLAY_LOSS_TIER_LABELS[idx]}</span>
                </span>
              ))}
            </div>
          </div>
        </div>
      );
    });
    Panel.displayName = 'GeoPinnedOverlayPanel';
    return { default: Panel };
  })
);

interface ChinaIspRotationSnapshot {
  activeIsp: ChinaReturnISP;
  autoCycle: boolean;
  globeHovered: boolean;
  hoveredCell: ChinaISPMatrixHoverPos | null;
  clock: IspRotationClockState;
}

/** 轻量外部订阅器：将 4.2s 中国四网轮换时钟与悬停态彻底隔离在局部子组件内，避免 NetworkPage 7,228 行全页 diff */
class ChinaIspRotationStore {
  private snap: ChinaIspRotationSnapshot;
  private listeners = new Set<() => void>();

  constructor() {
    const defaultAuto =
      typeof window === 'undefined'
        ? true
        : !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
    this.snap = {
      activeIsp: '电信',
      autoCycle: defaultAuto,
      globeHovered: false,
      hoveredCell: null,
      clock: { cycleKey: 0, durationMs: 4200, elapsedMs: 0, paused: !defaultAuto },
    };
  }

  subscribe = (fn: () => void) => {
    this.listeners.add(fn);
    return () => {
      this.listeners.delete(fn);
    };
  };

  getSnapshot = () => this.snap;

  private emit(next: ChinaIspRotationSnapshot) {
    this.snap = next;
    this.listeners.forEach((fn) => fn());
  }

  pickIsp = (isp: ChinaReturnISP) => {
    const clearHover = this.snap.hoveredCell && this.snap.hoveredCell.isp !== isp;
    if (this.snap.activeIsp === isp && !this.snap.autoCycle && !clearHover) return;
    this.emit({
      ...this.snap,
      activeIsp: isp,
      autoCycle: false,
      ...(clearHover ? { hoveredCell: null } : {}),
    });
  };

  advanceIsp = (isp: ChinaReturnISP) => {
    if (this.snap.activeIsp === isp) return;
    this.emit({ ...this.snap, activeIsp: isp });
  };

  toggleAutoCycle = () => {
    this.emit({ ...this.snap, autoCycle: !this.snap.autoCycle });
  };

  setAutoCycle = (autoCycle: boolean) => {
    if (this.snap.autoCycle === autoCycle) return;
    this.emit({ ...this.snap, autoCycle });
  };

  setGlobeHovered = (hovered: boolean) => {
    if (this.snap.globeHovered === hovered) return;
    this.emit({ ...this.snap, globeHovered: hovered });
  };

  setHoveredCell = (cell: ChinaISPMatrixHoverPos | null) => {
    const prev = this.snap.hoveredCell;
    if (
      prev === cell ||
      (prev && cell && prev.family === cell.family && prev.iata === cell.iata && prev.isp === cell.isp)
    ) {
      return;
    }
    this.emit({ ...this.snap, hoveredCell: cell });
  };

  setClock = (clock: IspRotationClockState) => {
    const p = this.snap.clock;
    if (
      p.cycleKey === clock.cycleKey &&
      p.durationMs === clock.durationMs &&
      p.elapsedMs === clock.elapsedMs &&
      p.paused === clock.paused
    ) {
      return;
    }
    this.emit({ ...this.snap, clock });
  };
}

const ChinaIspClockRunner: React.FC<{
  store: ChinaIspRotationStore;
  availableIsps: readonly ChinaReturnISP[];
  enabled: boolean;
  itemHealthMap: Partial<Record<ChinaReturnISP, LinkHealthState>>;
  resetKey: string;
  onNextSource?: () => void;
  sourceTour: boolean;
}> = React.memo(({ store, availableIsps, enabled, itemHealthMap, resetKey, onNextSource, sourceTour }) => {
  const snap = useSyncExternalStore(store.subscribe, store.getSnapshot, store.getSnapshot);
  const effectiveIsp: ChinaReturnISP = availableIsps.includes(snap.activeIsp)
    ? snap.activeIsp
    : (availableIsps[0] ?? snap.activeIsp);
  useEffect(() => {
    if (sourceTour && enabled && snap.autoCycle && availableIsps.length && effectiveIsp !== snap.activeIsp) {
      store.advanceIsp(effectiveIsp);
    }
  }, [sourceTour, enabled, snap.autoCycle, snap.activeIsp, availableIsps, effectiveIsp, store]);
  const clock = useIspRotationClock<ChinaReturnISP>({
    items: availableIsps,
    activeItem: effectiveIsp,
    onAdvance: store.advanceIsp,
    onCycleComplete: onNextSource,
    allowSingleItemCycle: Boolean(onNextSource),
    enabled: enabled && snap.autoCycle,
    hovered: Boolean(snap.hoveredCell || snap.globeHovered),
    itemHealthMap,
    resetKey,
  });
  useEffect(() => {
    store.setClock(clock);
  }, [store, clock]);
  return null;
});
ChinaIspClockRunner.displayName = 'ChinaIspClockRunner';

function ChinaSourceTourButton({ store, touring, onPlay, onPause }: {
  store: ChinaIspRotationStore;
  touring: boolean;
  onPlay: () => void;
  onPause: () => void;
}) {
  const cycling = useSyncExternalStore(store.subscribe, () => store.getSnapshot().autoCycle);
  const playing = touring && cycling;
  return <GlobePlaybackButton playing={playing} label={playing ? '暂停观测源轮播' : '播放观测源轮播'}
    onClick={playing ? onPause : onPlay} />;
}

const ConnectedChinaIspStrip: React.FC<{
  store: ChinaIspRotationStore;
  availableIsps: readonly ChinaReturnISP[];
  ispHealthMap: Partial<Record<ChinaReturnISP, LinkHealthState>>;
  compact?: boolean;
  preferHoveredIsp?: boolean;
}> = React.memo(({ store, availableIsps, ispHealthMap, compact, preferHoveredIsp }) => {
  const snap = useSyncExternalStore(store.subscribe, store.getSnapshot, store.getSnapshot);
  const effectiveIsp: ChinaReturnISP = availableIsps.includes(snap.activeIsp)
    ? snap.activeIsp
    : (availableIsps[0] ?? snap.activeIsp);
  return (
    <ChinaIspControlStrip
      compact={compact}
      activeIsp={preferHoveredIsp ? (snap.hoveredCell?.isp ?? effectiveIsp) : effectiveIsp}
      availableIsps={availableIsps}
      onSelectIsp={store.pickIsp}
      autoCycle={snap.autoCycle}
      onToggleAutoCycle={store.toggleAutoCycle}
      paused={Boolean(snap.hoveredCell || snap.globeHovered)}
      rotationClock={snap.clock}
      ispHealthMap={ispHealthMap}
    />
  );
});
ConnectedChinaIspStrip.displayName = 'ConnectedChinaIspStrip';


interface ConnectedChinaGlobeAndMatrixProps {
  store: ChinaIspRotationStore;
  availableIsps: readonly ChinaReturnISP[];
  chinaEntries: any[];
  routeRecords: Map<string, ChinaRouteRecord>;
  analysisRoutes: ChinaReturnRouteItem[] | null;
  traceMap: Record<string, NetTraceRecordItem>;
  metricStat: 'p50' | 'p95' | 'max';
  metricLabel: 'P50' | 'P95' | 'MAX';
  effectiveChinaFamily: 'ipv4' | 'ipv6';
  effectiveChinaProto: 'tcp' | 'icmp';
  srcHostId: string;
  selectedLines: CompareLineMeta[];
  pinnedLines: any[];
  overviewHealthGroups: any;
  chinaGlobeSource: any;
  sourceMarkers: ChinaReturnSource[];
  onPickSource: (id: string) => void;
  onClearSource: () => void;
  sourceTour: boolean;
  isMobile: boolean;
  isSoftNetRefreshing: boolean;
  windowShortLabel: string;
  onToggleCompareTarget: (lineMeta: any) => void;
  onOpenTrace: (key: string) => void;
  onHealthOpenChange: (open: boolean) => void;
  onFocusHealthGroup: (group: HealthGroupItem, primaryIsp?: string) => void;
  onCompareHealthGroup: (members: string[], group: HealthGroupItem) => void;
  /** 桌面沉浸全幅舞台顶部悬浮控制浮岛 */
  desktopTopOverlay: (healthButton: React.ReactNode) => React.ReactNode;
  /** 是否存在待展示的延迟趋势面板 */
  splitActive?: boolean;
  /** 宽屏右侧滑入的完整延迟趋势面板（含烟雾/散点/叠加图及直方图） */
  splitTrendPanel?: ChinaISPStageTrendPanelProp;
  onCollapse: () => void;
}

/** 隔离中国四网地球与城市矩阵：useMemo 缓存 matrixCells/globeRoutes，避免击穿 React.memo 与整页重渲染 */
const ConnectedChinaGlobeAndMatrix: React.FC<ConnectedChinaGlobeAndMatrixProps> = React.memo(({
  store,
  availableIsps,
  chinaEntries, routeRecords, analysisRoutes,
  traceMap,
  metricStat,
  metricLabel,
  effectiveChinaFamily,
  effectiveChinaProto,
  srcHostId,
  selectedLines,
  pinnedLines,
  overviewHealthGroups,
  chinaGlobeSource,
  sourceMarkers, onPickSource, onClearSource, sourceTour,
  isMobile,
  isSoftNetRefreshing,
  windowShortLabel,
  onToggleCompareTarget,
  onOpenTrace,
  onHealthOpenChange,
  onFocusHealthGroup,
  onCompareHealthGroup,
  desktopTopOverlay,
  splitActive = false,
  splitTrendPanel,
  onCollapse,
}) => {
  const [matrixExpanded, setMatrixExpanded] = useState(false);
  const snap = useSyncExternalStore(store.subscribe, store.getSnapshot, store.getSnapshot);
  const effectiveIsp: ChinaReturnISP = availableIsps.includes(snap.activeIsp)
    ? snap.activeIsp
    : (availableIsps[0] ?? snap.activeIsp);

  const { matrixCells, globeRoutes } = useMemo(() => {
    const selKeySet = new Set(selectedLines.map((s) => s.key));
    const cells: ChinaISPMatrixCell[] = [];
    const routes: ChinaReturnRouteItem[] = [];

    // 地图和矩阵仅接收实际启用的单元格，未提供的运营商由矩阵补空位。
    const seen = new Set<string>();
    for (const entry of chinaEntries) {
      const fam = entry.lineMeta.family;
      const { iata, cityLabel, isp } = entry.meta;
      const traceKey = `${fam}|${iata}|${isp}`;
      if (seen.has(traceKey)) continue;
      seen.add(traceKey);
      const r = entry.rank;
      const k = lineKey(entry.lineMeta);
      const traceRec = traceMap[traceKey] || null;
      const p50Val = r?.p50_ms && r.p50_ms > 0 ? r.p50_ms : r?.mean_ms || 0;
      const p95Val = r?.p95_ms || 0;
      const maxVal = r?.max_ms || 0;
      const openTrace = () => onOpenTrace(pinnedLineKey(srcHostId, entry.lineMeta));

      cells.push({
        family: fam,
        iata,
        isp,
        active: selKeySet.has(k),
        enabled: entry.target.enabled,
        protocol: entry.target.protocol,
        port: entry.target.protocol === 'icmp' ? undefined : entry.target.target_port,
        sampleCount: r?.sample_count || 0,
        status: r?.status,
        p50Ms: p50Val,
        meanMs: r?.mean_ms || 0,
        p95Ms: p95Val,
        maxMs: maxVal,
        lossPct: r?.loss_pct || 0,
        waypoints: traceRec?.waypoints,
        trace: {
          hasRecord: Boolean(traceRec),
          success: Boolean(traceRec?.success),
          routeLabel: traceRec?.route_label,
          routeDetail: traceRec?.route_detail,
          routeTier: traceRec?.route_tier,
          hopCount: traceRec?.hop_count,
          changedFrom: traceRec?.changed_from,
        },
        live: r?.live,
        health: r?.health,
        onToggleSelect: () => onToggleCompareTarget(entry.lineMeta),
        onOpenTrace: openTrace,
      });

      const record = routeRecords.get(pinnedLineKey(srcHostId, entry.lineMeta));
      if (record) routes.push({
        ...record, active: selKeySet.has(k),
        onToggleSelect: () => onToggleCompareTarget(entry.lineMeta),
        onOpenTrace: openTrace,
      });
    }
    return { matrixCells: cells, globeRoutes: routes };
  }, [
    chinaEntries,
    routeRecords,
    traceMap,
    selectedLines,
    srcHostId,
    onToggleCompareTarget,
    onOpenTrace,
  ]);

  const { chinaMemberMetaMap, chinaHealthGroups } = useMemo(() => {
    const memberMeta: Record<string, LinkHealthGroupMemberMeta> = {};
    const famIdSet = new Set<string>();
    for (const x of chinaEntries) {
      const fam = (x.target.address_family || 'ipv4') === 'ipv6' ? 'ipv6' : 'ipv4';
      if (fam !== effectiveChinaFamily || !x.target.id) continue;
      famIdSet.add(x.target.id);
      memberMeta[x.target.id] = {
        isp: x.meta.isp,
        iata: x.meta.iata,
        liveP50Ms: x.rank?.live?.p50_ms > 0 ? x.rank.live.p50_ms : undefined,
        baselineP50Ms: x.rank?.health?.baseline_p50_ms > 0 ? x.rank.health.baseline_p50_ms : undefined,
      };
    }
    const rawGroups: HealthGroupItem[] = Array.isArray(overviewHealthGroups)
      ? overviewHealthGroups
      : [];
    const filtered = rawGroups.filter((g) => {
      if (!g) return false;
      if (g.scope === 'route' || g.scope === 'isp') return true;
      if (g.scope === 'source' || g.scope === 'target') {
        return Array.isArray(g.members) && g.members.some((id) => famIdSet.has(id));
      }
      return false;
    });
    return { chinaMemberMetaMap: memberMeta, chinaHealthGroups: filtered };
  }, [chinaEntries, effectiveChinaFamily, overviewHealthGroups]);

  const selectedChinaTargetIds = useMemo(() => {
    const set = new Set<string>();
    for (const s of selectedLines) {
      if (
        (s.family === 'ipv6' ? 'ipv6' : 'ipv4') === effectiveChinaFamily &&
        (!s.protocol || s.protocol.toLowerCase() === effectiveChinaProto)
      ) {
        set.add(s.target_id);
      }
    }
    for (const p of pinnedLines) {
      if (
        p.source_host_id === srcHostId &&
        (p.family === 'ipv6' ? 'ipv6' : 'ipv4') === effectiveChinaFamily &&
        (!p.protocol || p.protocol.toLowerCase() === effectiveChinaProto)
      ) {
        set.add(p.target_id);
      }
    }
    return set;
  }, [selectedLines, pinnedLines, srcHostId, effectiveChinaFamily, effectiveChinaProto]);

  const domesticSource = useMemo(
    () => isChinaMainlandGatewaySource(chinaGlobeSource),
    [chinaGlobeSource]
  );

  const hoveredRoute = useMemo(
    () =>
      snap.hoveredCell && snap.hoveredCell.family === effectiveChinaFamily
        ? { iata: snap.hoveredCell.iata, isp: snap.hoveredCell.isp }
        : null,
    [snap.hoveredCell, effectiveChinaFamily]
  );

  const healthButton = useMemo(
    () => (
      <LinkHealthButton
        compact={isMobile}
        groups={chinaHealthGroups}
        onOpenChange={onHealthOpenChange}
        memberMetaMap={chinaMemberMetaMap}
        family={effectiveChinaFamily}
        protocol={effectiveChinaProto}
        selectedMembers={selectedChinaTargetIds}
        onFocusGroup={onFocusHealthGroup}
        onCompareGroup={onCompareHealthGroup}
      />
    ),
    [
      isMobile,
      chinaHealthGroups,
      chinaMemberMetaMap,
      effectiveChinaFamily,
      effectiveChinaProto,
      selectedChinaTargetIds,
      onHealthOpenChange,
      onFocusHealthGroup,
      onCompareHealthGroup,
    ]
  );

  const srcKey = chinaGlobeSource?.name || '';
  const prevSrcKeyRef = useRef<string>(srcKey);
  const [matrixFadeParity, setMatrixFadeParity] = useState<0 | 1 | 2>(0);
  useEffect(() => {
    if (prevSrcKeyRef.current && srcKey && prevSrcKeyRef.current !== srcKey) {
      setMatrixFadeParity((p) => (p === 1 ? 2 : 1));
    }
    prevSrcKeyRef.current = srcKey;
  }, [srcKey]);
  const matrixFadeClass =
    matrixFadeParity === 1
      ? 'hm-china-src-fade-a'
      : matrixFadeParity === 2
        ? 'hm-china-src-fade-b'
        : '';

  // 桌面端：沉浸式全幅悬浮舞台（地图铺满视口，顶部控制栏与底部运营商矩阵悬浮；宽屏选中链路后地球缩放移至左侧，右侧滑入完整趋势面板）
  return (
      <ChinaISPStage
        splitActive={splitActive}
        matrixExpanded={matrixExpanded}
        bottomFadeClassName={matrixFadeClass}
        topOverlay={desktopTopOverlay(healthButton)}
        renderGlobe={(layout: ChinaISPStageGlobeLayout) => (
          <Suspense
            fallback={
              <div className="h-full w-full">
                <GlobeLoadingPlaceholder height="100%" label="正在加载回国路由地图…" />
              </div>
            }
          >
            <ChinaReturnGlobe
              source={chinaGlobeSource}
              sourceMarkers={sourceMarkers}
              onPickSource={onPickSource}
              onClearSource={onClearSource}
              family={effectiveChinaFamily}
              metricLabel={metricLabel}
              routes={globeRoutes}
              analysisRoutes={analysisRoutes}
              activeIsp={effectiveIsp}
              onSelectIsp={store.pickIsp}
              autoCycle={snap.autoCycle}
              onToggleAutoCycle={store.toggleAutoCycle}
              pauseOnCanvasHover={!sourceTour}
              onCanvasHoverChange={store.setGlobeHovered}
              hoveredRoute={hoveredRoute}
              immersive
              height="100%"
              viewportInsetRight={layout.insetRight}
              viewportInsetTop={layout.insetTop}
              viewportInsetBottom={layout.insetBottom}
              controlsTopOffset={layout.controlsTopOffset}
              legendBottomOffset={layout.legendBottomOffset}
              hideLegend={layout.hideLegend}
              loading={isSoftNetRefreshing}
            />
          </Suspense>
        )}
        bottomOverlay={
          <ChinaISPMatrix
            floating
            onExpandedChange={setMatrixExpanded}
            metricStat={metricStat}
            family={effectiveChinaFamily}
            highlightedIsp={effectiveIsp}
            autoCycle={snap.autoCycle}
            rotationClock={snap.clock}
            windowLabel={windowShortLabel}
            availableIspCount={availableIsps.length}
            onSelectIsp={store.pickIsp}
            onHoverCell={store.setHoveredCell}
            isDomesticSource={domesticSource}
            cells={matrixCells}
          />
        }
        splitTrendPanel={splitTrendPanel}
        onCollapse={onCollapse}
      />
    );
});
ConnectedChinaGlobeAndMatrix.displayName = 'ConnectedChinaGlobeAndMatrix';

function buildAdminHostTelemetry(rawItems: any[]): GeoHostTelemetry[] {
  const nowMs = Date.now();
  const out: GeoHostTelemetry[] = [];
  for (const entry of rawItems) {
    const h = entry?.host ?? entry;
    if (!h?.id || h.status === 'retired') continue;
    const latest = entry?.latest;
    const billing = entry?.billing;
    const online = Boolean(entry?.online ?? h.status === 'online');
    const lastSeenMs =
      typeof latest?.ts_ms === 'number' && latest.ts_ms > 0
        ? latest.ts_ms
        : h.last_heartbeat_at
          ? Date.parse(h.last_heartbeat_at) || undefined
          : undefined;
    const stale = Boolean(online && lastSeenMs && nowMs - lastSeenMs > 180_000);
    const isDomestic =
      String(h.region || '').toUpperCase() === 'HOME' ||
      String(h.region || '').toUpperCase() === 'CN' ||
      isChinaMainlandGatewaySource(h);
    out.push({
      id: String(h.id),
      alias: String(h.name || h.id),
      iata: h.iata ? String(h.iata).trim().toUpperCase() : undefined,
      region: h.region || undefined,
      lat: typeof h.lat === 'number' ? h.lat : undefined,
      lon: typeof h.lon === 'number' ? h.lon : undefined,
      online,
      stale,
      lastSeenMs,
      healthScore: typeof latest?.health_score === 'number' ? latest.health_score : undefined,
      cpuPct: typeof latest?.cpu_used_pct === 'number' ? latest.cpu_used_pct : undefined,
      memPct: typeof latest?.mem_used_pct === 'number' ? latest.mem_used_pct : undefined,
      rxBps: typeof latest?.net_rx_bps === 'number' ? latest.net_rx_bps : undefined,
      txBps: typeof latest?.net_tx_bps === 'number' ? latest.net_tx_bps : undefined,
      uptimeSec: typeof latest?.uptime_sec === 'number' ? latest.uptime_sec : undefined,
      billing:
        billing && Number(billing.quota_bytes || 0) > 0
          ? {
              billedBytes: Number(billing.billed_bytes || 0),
              quotaBytes: Number(billing.quota_bytes || 0),
              quotaUsedPct: Number(billing.quota_used_pct || 0),
              billedP95Mbps: Number(billing.billed_p95_mbps || 0),
            }
          : null,
      hasChinaNet: Boolean(h.kind === 'agent' && h.modules?.net_probe && !isDomestic),
    });
  }
  return out;
}

function useAdminHostTelemetry(liveFleetProp: any, fallbackFleet: any): GeoHostTelemetry[] {
  const storeLiveFleet = useLiveFleet();
  const sourceFleet = liveFleetProp ?? storeLiveFleet ?? fallbackFleet;
  return useMemo<GeoHostTelemetry[]>(() => buildAdminHostTelemetry(sourceFleet?.hosts || []), [sourceFleet]);
}

type GlobalLiveGlobeHostProps = Omit<WorldGeoMapProps, 'hostTelemetry'> & {
  liveFleet?: any;
  fallbackFleet: any;
};

/** 仅在 global 子页签挂载时订阅实时 fleet 遥测，避免 10s 轮询击穿整页 NetworkPage */
const GlobalLiveGlobeHost: React.FC<GlobalLiveGlobeHostProps> = React.memo(
  ({ liveFleet, fallbackFleet, ...mapProps }) => {
    const hostTelemetry = useAdminHostTelemetry(liveFleet, fallbackFleet);
    return <WorldGeoMap {...mapProps} hostTelemetry={hostTelemetry} />;
  }
);
GlobalLiveGlobeHost.displayName = 'GlobalLiveGlobeHost';

interface NetworkPageProps {
  headerHost: HTMLElement | null;
  fleet: any;
  chinaTargetCount: number | null;
  onConfigureChinaTargets: (hostId?: string) => void;
  /** 实时主机遥测快照（仅用于全球网络 3D 地球巡航/点击浮窗融合 CPU/RAM/流量/在线时长） */
  liveFleet?: any;
  /** 点击 3D 地球节点浮窗「详情」快捷跳转至节点详情页 */
  onSelectHost?: (hostId: string) => void;
}

interface CompareLineMeta {
  key: string;
  target_id: string;
  target_name: string;
  protocol: string;
  family: string;
  route_mode: string;
  relay_host_id?: string;
}

interface PinnedChinaLine {
  pinKey: string;
  source_host_id: string;
  source_host_name: string;
  target_id: string;
  target_name: string;
  protocol: string;
  family: string;
  route_mode: string;
  relay_host_id?: string;
  iata?: string;
  city_label?: string;
  isp?: string;
  trace?: NetTraceRecordItem | null;
}

interface PinnedGeoLatencyItem {
  pinKey: string;
  source_host_id: string;
  source_host_name: string;
  source_iata?: string;
  target_id: string;
  target_name: string;
  target_host_id?: string;
  target_iata?: string;
  protocol: string;
  family: string;
  route_mode: string;
  relay_host_id?: string;
  relay_host_name?: string;
}

interface PinnedGeoBandwidthItem {
  pinKey: string;
  sourceHostId: string;
  sourceHostName: string;
  sourceIATA?: string;
  sourceInboundEnabled: boolean;
  targetHostId: string;
  targetHostName: string;
  targetIATA?: string;
  targetInboundEnabled: boolean;
  directFamily: 'ipv4' | 'ipv6';
  relayHostId?: string;
  relayHostName?: string;
  relayIATA?: string;
  segmentAFamily: TransferIPFamilyOption;
  segmentBFamily: TransferIPFamilyOption;
  routeMode: 'direct' | 'relay';
  protocol: 'tcp' | 'udp';
  durationSec: number;
  targetMbps: number;
  result: BandwidthTestResult | null;
}

function geoBwPinKey(
  sourceHostId: string,
  targetHostId: string,
  directFamily: string,
  routeMode: string,
  protocol: string
): string {
  return `${sourceHostId}|${targetHostId}|${directFamily || 'auto'}|${routeMode || 'direct'}|${protocol || 'tcp'}`;
}

function pinnedLineKey(sourceHostId: string, t: any): string {
  return `${sourceHostId}|${lineKey(t)}`;
}

function probeEndpoint(target: { target_addr?: string; target_port?: number; protocol: string }, hostName?: string) {
  const address = target.target_addr?.trim();
  if (!address) return hostName || '未提供';
  if (target.protocol === 'icmp' || !target.target_port) return address;
  return `${address.includes(':') ? `[${address}]` : address}:${target.target_port}`;
}

function chinaHistogramTitle(lines: PinnedHistogramLineRef[]): string {
  return formatHistogramPinTitle(lines.map(line => ({
    sourceHostId: line.source_host_id,
    sourceHostName: line.source_host_name,
    targetName: line.target_name,
  })), '四网延迟分布直方图');
}

const EMPTY_SAMPLES: any[] = [];

function seriesTarget(
  key: string,
  source: string,
  line: Pick<CompareLineMeta, 'target_id' | 'protocol' | 'family' | 'route_mode'>,
  includeMeta = true,
): AdminSeriesTarget {
  return {
    key,
    source_host_id: source,
    target_id: line.target_id,
    protocol: line.protocol || undefined,
    family: line.family || undefined,
    route_mode: line.route_mode || undefined,
    include_meta: includeMeta,
  };
}

function formatWindowShortLabel(
  tr: TimeRangeValue,
  win: { fromMs: number; toMs: number }
): string {
  const preset = GRAFANA_PRESETS.find((p) => p.fromExpr === tr.fromExpr && p.toExpr === tr.toExpr);
  if (preset?.shortLabel) return preset.shortLabel;
  if (tr.toExpr === 'now') {
    const m = /^now-(\d+[smhdwM])$/.exec(tr.fromExpr);
    if (m) return m[1];
  }
  const spanMs = Math.max(60_000, win.toMs - win.fromMs);
  if (spanMs < 3600_000) return `${Math.round(spanMs / 60_000)}m`;
  if (spanMs < 48 * 3600_000) return `${Math.round(spanMs / 3600_000)}h`;
  return `${Math.round(spanMs / (24 * 3600_000))}d`;
}

/** 仅在异常态挂载的轻量化异常持续时长文本，healthy 状态下零 30s ticker 订阅 */
const LiveDurationLabel: React.FC<{ startedAtMs?: number | null; prefix?: string }> = React.memo(
  ({ startedAtMs, prefix = '' }) => {
    const nowMs = useNowTick(30000);
    const dur = formatDurationSince(startedAtMs, nowMs);
    if (!dur) return null;
    return (
      <>
        {prefix}
        {dur}
      </>
    );
  }
);

const NETWORK_SUB_TABS = ['global', 'china', 'relay', 'targets'] as const;
const NETWORK_PROTOS = ['tcp', '', 'tls', 'icmp'] as const;
const NETWORK_FAMILIES = ['', 'ipv4', 'ipv6'] as const;
const NETWORK_METRIC_STATS = ['p50', 'p95', 'max'] as const;
const NETWORK_CHINA_PROTOS = ['tcp', 'icmp'] as const;
const NETWORK_CHART_MODES = ['smokeping', 'overlay'] as const;
const NETWORK_DETAIL_CHART_TABS = ['trend', 'histogram'] as const;
const NETWORK_TARGET_CATEGORIES = ['all', 'custom', 'nodes', 'china'] as const;
const NETWORK_REFRESH_SECS = [0, 10, 15, 30, 60, 300] as const;

const DEFAULT_NETWORK_TIME_RANGE: TimeRangeValue = {
  fromExpr: 'now-6h',
  toExpr: 'now',
  label: '近 6 小时',
};

export const NetworkPage: React.FC<NetworkPageProps> = ({
  headerHost,
  fleet,
  chinaTargetCount,
  onConfigureChinaTargets,
  liveFleet,
  onSelectHost,
}) => {
  const hosts: any[] = useMemo(() => (fleet?.hosts || []).map((x: any) => x.host), [fleet]);
  const onlineHostIds = useMemo(() => {
    const s = new Set<string>();
    for (const x of fleet?.hosts || []) {
      if (x?.online || x?.host?.status === 'online') s.add(x.host.id);
    }
    return s;
  }, [fleet]);
  const agentHosts = useMemo(() => hosts.filter((h) => h.kind === 'agent'), [hosts]);
  const netHosts = useMemo(
    () => hosts.filter((h) => h.kind === 'agent' && h.status !== 'retired' && h.modules?.net_probe),
    [hosts]
  );
  const sourceCandidates = useMemo(() => netHosts.map(h => ({
    id: h.id as string, iata: h.iata, region: h.region, online: onlineHostIds.has(h.id),
  })), [netHosts, onlineHostIds]);
  const noNetHosts = fleet != null && netHosts.length === 0;
  const hostNameMap = useMemo(() => {
    const m = new Map<string, string>();
    hosts.forEach((h) => m.set(h.id, h.name));
    return m;
  }, [hosts]);
  const hostIATAMap = useMemo(() => {
    const m = new Map<string, string>();
    hosts.forEach((h) => {
      if (h?.id && h?.iata) m.set(h.id, String(h.iata).toUpperCase());
    });
    return m;
  }, [hosts]);

  const [subTab, setSubTab] = useState<'global' | 'china' | 'relay' | 'targets'>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_SUB_TAB, 'global', NETWORK_SUB_TABS)
  );
  const [relayRules, setRelayRules] = useState<RelayRouteRuleItem[]>([]);
  const [relayRulesStatus, setRelayRulesStatus] = useState<'loading' | 'ready' | 'error'>('loading');
  const [relayRulesError, setRelayRulesError] = useState('');
  const [relaySourceHostId, setRelaySourceHostId] = useState<string>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_RELAY_SOURCE_HOST_ID, '')
  );
  // 全球视图从上次确认的平台配置起步，避免临时切源或四网轮播成为下次的起点。
  const [cachedDefault] = useState(() => readPrefString(VIEW_PREF_KEYS.NETWORK_APPLIED_DEFAULT_SRC_ID, ''));
  const [srcHostId, setSrcHostId] = useState<string>(() => subTab === 'global'
    ? pickDefaultSource(sourceCandidates, cachedDefault)?.id ?? ''
    : readPrefString(VIEW_PREF_KEYS.NETWORK_SRC_HOST_ID, '')
  );
  const [proto, setProto] = useState<string>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_PROTO, 'tcp', NETWORK_PROTOS)
  );
  const [family, setFamily] = useState<string>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_FAMILY, '', NETWORK_FAMILIES)
  );
  const [selectedMetricStat, setMetricStat] = useState<'p50' | 'p95' | 'max'>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_METRIC_STAT, 'p50', NETWORK_METRIC_STATS)
  );

  const metricStat = subTab === 'global' ? 'p50' : selectedMetricStat;

  // Grafana 级自定义时间范围与自动刷新周期（默认最近 6 小时，相对时间窗持久化记忆）
  const [timeRange, setTimeRange] = useState<TimeRangeValue>(() =>
    readPrefTimeRange(VIEW_PREF_KEYS.NETWORK_TIME_RANGE, DEFAULT_NETWORK_TIME_RANGE)
  );
  const [refreshSec, setRefreshSec] = useState<number>(() =>
    readPrefNumber(VIEW_PREF_KEYS.NETWORK_REFRESH_SEC, 15, NETWORK_REFRESH_SECS)
  );
  // 中国四网协议视图（tcp / icmp）、曲线展示形态（smokeping / overlay）与全局滑动削峰档位（0~100）
  const [chinaProto, setChinaProto] = useState<'tcp' | 'icmp'>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_CHINA_PROTO, 'tcp', NETWORK_CHINA_PROTOS)
  );
  const [err, setErr] = useState('');
  const {
    refreshTick, resolvedWindow, rangeKey, effectiveChinaProto, chinaISPICMPEnabled,
    serverDefaultSourceId, serverDefaultLoaded, overview: loadedOverview, targets, schedule, loadedSrcHostId, loadedSubTab,
    overviewLoading, overviewLoaded, overviewActiveRefresh, backboneData, traceMap, awaitingTrace, loadTraces,
    setTraces, triggerManualOverviewRefresh, clearOverview, advance: refreshNetwork,
  } = useNetworkOverview({ srcHostId, subTab, proto, family, chinaProto, setChinaProto, timeRange, refreshSec, setErr });
  // 切源或从仅查询四网协议的页面返回时，旧目录不能覆盖新观测源，加载失败也一样。
  const awaitingGlobal = subTab === 'global' && (loadedSubTab !== 'global' || loadedSrcHostId !== srcHostId);
  const overview = awaitingGlobal ? null : loadedOverview;
  const traceIndex: TraceFamilyIndex | undefined = overview?.global_trace_families;
  const probePlan = schedule?.source_host_id === srcHostId ? schedule : undefined;
  // 中国四网协议栈开关（IPv4 | IPv6 统一在顶部控制栏切换，保留另一栈已选趋势对比线路）
  const [chinaFamily, setChinaFamily] = useState<'ipv4' | 'ipv6'>('ipv4');
  // 存在固定曲线时允许一键收起右侧延迟趋势抽屉以回弹全屏地图，再选中链路自动展开
  const [chinaTrendDismissed, setChinaTrendDismissed] = useState<boolean>(false);
  // 4.2s 运营商轮换时钟与悬停态隔离在独立外部 store 中，避免触发 NetworkPage 7,228 行全页 diff
  const chinaIspStoreRef = useRef<ChinaIspRotationStore | null>(null);
  if (!chinaIspStoreRef.current) {
    chinaIspStoreRef.current = new ChinaIspRotationStore();
  }
  const chinaIspStore = chinaIspStoreRef.current;
  // 手动切源锁定序号：仅用户手动切源时递增；初始化默认选源与 15s 自动刷新绝不递增
  const [lockSourceNonce, setLockSourceNonce] = useState<number>(0);
  const [chinaHealthOpen, setChinaHealthOpen] = useState(false);
  const [chinaSourceTour, setChinaSourceTour] = useState(false);
  const [chinaTourEpoch, setChinaTourEpoch] = useState(0);
  const skippedTourSources = useRef(new Set<string>());
  const pickSourceManually = useCallback((nextId: string) => {
    if (!nextId) return;
    setChinaSourceTour(false);
    setSrcHostId(nextId);
    setLockSourceNonce((n) => n + 1);
  }, []);
  const [chinaChartMode, setChinaChartMode] = useState<'smokeping' | 'overlay'>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_CHINA_CHART_MODE, 'smokeping', NETWORK_CHART_MODES)
  );
  const [peakClip, setPeakClip] = useState<number>(0);

  // 监听明暗主题切换，确保同屏叠加图的同色系丢包加深色阶实时适配白底/深底
  const [isLightTheme, setIsLightTheme] = useState<boolean>(
    () => typeof document !== 'undefined' && document.documentElement.classList.contains('light')
  );
  useEffect(() => {
    if (typeof document === 'undefined') return;
    const obs = new MutationObserver(() => {
      setIsLightTheme(document.documentElement.classList.contains('light'));
    });
    obs.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
    return () => obs.disconnect();
  }, []);

  // 只记明确选中的线路。切换时间、矩阵或固定线路时重新核对目录，不复用上一条路由的跳点。
  const [chinaTraceKey, setChinaTraceKey] = useState('');
  const [geoChinaKey, setGeoChinaKey] = useState('');
  const [chinaTraceCursor, setChinaTraceCursor] = useState<TraceCursor | null>(null);
  const [chinaDetailChart, setChinaDetailChart] = useState<'trend' | 'histogram'>('trend');
  useEffect(() => { setChinaTraceKey(''); }, [srcHostId, subTab, effectiveChinaProto]);

  const metricLabel: 'P50' | 'P95' | 'MAX' = metricStat === 'p50' ? 'P50' : metricStat === 'max' ? 'MAX' : 'P95';
  const pickMetric = (item: any): number => {
    if (!item) return 0;
    if (metricStat === 'p50') return Number((item.p50_ms > 0 ? item.p50_ms : item.mean_ms) ?? item.p95_ms ?? 0);
    if (metricStat === 'max') return Number(item.max_ms ?? item.p95_ms ?? 0);
    return Number(item.p95_ms ?? item.p50_ms ?? item.mean_ms ?? 0);
  };
  const pickSampleP50 = (s: any): number => {
    if (!s) return 0;
    if (Number(s.p50_ms) > 0) return Number(s.p50_ms);
    if (Array.isArray(s.raw_samples_ms)) {
      const ok = s.raw_samples_ms.filter((v: any) => typeof v === 'number' && Number.isFinite(v) && v >= 0).sort((a: number, b: number) => a - b);
      if (ok.length > 0) return ok[Math.min(ok.length - 1, Math.max(0, Math.ceil(ok.length * 0.5) - 1))];
    }
    return Number(s.mean_ms > 0 ? s.mean_ms : s.p95_ms || 0);
  };
  const [msg, setMsg] = useState('');
  const isMobile = useIsMobile();

  // 全球地图的显示选项只作用于当前页面，不修改探测目标或四网配置。
  const [showChinaPoints, setShowChinaPoints] = useState(false);
  const [regionFocusRequest, setRegionFocusRequest] = useState(0);
  const [geoFocusRegion, setGeoFocusRegion] = useState<GlobeRegionKey>('GLOBAL');
  const [mobileGeoListTab, setMobileGeoListTab] = useState<'cities' | 'targets'>('cities');
  const [mobileGeoListExpanded, setMobileGeoListExpanded] = useState(false);
  const [globeSheet, setGlobeSheet] = useState<'ranking' | 'pins' | null>(null);
  const [mobileAddTargetOpen, setMobileAddTargetOpen] = useState(false);
  const [mobileDeleteTarget, setMobileDeleteTarget] = useState<any | null>(null);

  // 全球网络目标详情状态 + 地球当前聚焦城市（驱动「代表节点」卡片） + 跨源临时固定对比状态
  const [geoInspect, setGeoInspect] = useState<GeoInspectState | null>(null);
  const geoPanelOpen = geoInspect !== null;
  const [preferredGeoDetailView, setGeoDetailView] = useState<LinkDetailView>('latency');
  const [traceSelection, setTraceSelection] = useState<TraceLink | null>(null);
  const [traceCursor, setTraceCursor] = useState<TraceCursor | null>(null);
  const closeObservation = useCallback(() => {
    setGeoInspect(null);
    setTraceSelection(null);
  }, []);
  const showBackbone = useCallback(() => {
    closeObservation();
    setGeoFocusRegion('GLOBAL');
    setLockSourceNonce(0);
  }, [closeObservation]);

  const pickGlobalSource = useCallback((nextId: string) => {
    if (!nextId) return;
    // 选中当前目标作为源，与对调按钮语义相同。切到第三台则沿用原目标。
    if (nextId !== srcHostId) {
      if (geoInspect?.nodeKey === 'host:' + nextId) {
        setGeoInspect(reverseObservation(geoInspect, srcHostId, hostNameMap.get(srcHostId) || srcHostId));
        setTraceSelection(prev => prev?.sourceHostId === srcHostId && prev.targetHostId === nextId
          ? { sourceHostId: nextId, targetHostId: srcHostId, family: prev.family } : null);
      } else {
        setTraceSelection(null);
      }
    }
    setGeoFocusRegion('GLOBAL');
    pickSourceManually(nextId);
  }, [geoInspect, srcHostId, hostNameMap, pickSourceManually]);

  const [geoChartFullscreen, setGeoChartFullscreen] = useState(false);
  const [geoDetailChartTab, setGeoDetailChartTab] = useState<'trend' | 'histogram'>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_GEO_DETAIL_TAB, 'trend', NETWORK_DETAIL_CHART_TABS)
  );
  const [pinnedGeoLatency, setPinnedGeoLatency] = useState<PinnedGeoLatencyItem[]>([]);
  const [geoPinChartMode, setGeoPinChartMode] = useState<'smokeping' | 'overlay'>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_GEO_PIN_CHART_MODE, 'smokeping', NETWORK_CHART_MODES)
  );
  const [geoPinIncludeActive, setGeoPinIncludeActive] = useState<boolean>(true);
  const [geoOverlayHiddenKeys, setGeoOverlayHiddenKeys] = useState<Set<string>>(() => new Set());
  const [pinnedGeoHistograms, setPinnedGeoHistograms] = useState<PinnedHistogramCard[]>([]);
  const [geoCompareHistClipRange, setGeoCompareHistClipRange] = useState<{ minMs: number; maxMs: number } | null>(null);
  const [geoCompareHistResetNonce, setGeoCompareHistResetNonce] = useState(0);
  const [pinnedGeoBandwidth, setPinnedGeoBandwidth] = useState<PinnedGeoBandwidthItem[]>([]);
  // Sheet 关闭时只移走测速卡的容器，保留尚未返回任务编号的启动请求及后续轮询。
  const [bandwidthHost] = useState(() => document.createElement('div'));
  const attachBandwidth = useCallback((node: HTMLDivElement | null) => {
    if (node) node.appendChild(bandwidthHost);
    else bandwidthHost.remove();
  }, [bandwidthHost]);
  const [activeGeoBwSnap, setActiveGeoBwSnap] = useState<BandwidthPinSnapshot>({
    routeMode: 'direct',
    protocol: 'tcp',
    durationSec: 10,
    targetMbps: 100,
    result: null,
  });

  useEffect(() => {
    if (subTab !== 'global' || !geoInspect) {
      setGeoChartFullscreen(false);
      setActiveGeoBwSnap((prev) => (prev.result ? { ...prev, result: null } : prev));
    }
  }, [subTab, geoInspect]);

  // 多线对比状态（中国四网选线趋势 + 跨源临时固定面板 + 固定直方图）
  const [selectedLines, setSelectedLines] = useState<CompareLineMeta[]>([]);
  const [pinnedLines, setPinnedLines] = useState<PinnedChinaLine[]>([]);
  const [pinnedChinaHistograms, setPinnedChinaHistograms] = useState<PinnedHistogramCard[]>([]);
  const [chinaHistClipRange, setChinaHistClipRange] = useState<{ minMs: number; maxMs: number } | null>(null);
  const [chinaHistResetNonce, setChinaHistResetNonce] = useState(0);
  useEffect(() => {
    if (selectedLines.length === 0 && pinnedLines.length === 0) {
      setChinaHistClipRange(null);
    }
  }, [selectedLines.length, pinnedLines.length]);
  const handleClearChinaHistClip = useCallback(() => {
    setChinaHistClipRange(null);
    setChinaHistResetNonce((n) => n + 1);
  }, []);
  const handleClearGeoCompareHistClip = useCallback(() => {
    setGeoCompareHistClipRange(null);
    setGeoCompareHistResetNonce((n) => n + 1);
  }, []);

  // 新建 / 编辑持续探测目标（默认仅 IPv4；选择支持入站的已纳管节点时默认 Agent TLS 共用；TCPing 可选接受 RST 计延迟，默认关闭）
  const [editingTarget, setEditingTarget] = useState<any | null>(null);
  const [newName, setNewName] = useState('');
  const [newDstHost, setNewDstHost] = useState('');
  const [newAddr, setNewAddr] = useState('');
  const [newPort, setNewPort] = useState('');
  const [newProto, setNewProto] = useState<'tls' | 'tcp' | 'icmp'>('tcp');
  const [newFamily, setNewFamily] = useState<'ipv4' | 'ipv6' | 'dual'>('ipv4');
  const [newAcceptRST, setNewAcceptRST] = useState(false);
  const [addingTarget, setAddingTarget] = useState(false);
  const [targetError, setTargetError] = useState('');
  useEffect(() => {
    setTargetError('');
  }, [srcHostId, newDstHost, newAddr, newPort, newProto, newFamily]);

  // 探测目标批量选择与删除
  const [selectedTargetIds, setSelectedTargetIds] = useState<Set<string>>(() => new Set());
  const [mobileBatchMode, setMobileBatchMode] = useState(false);
  const [batchDeleteConfirmOpen, setBatchDeleteConfirmOpen] = useState(false);
  const [batchDeleting, setBatchDeleting] = useState(false);

  // 切换观测源时退出另一源的编辑态并清空批量选择，避免跨源误保存/误删
  useEffect(() => {
    setEditingTarget((prev: any | null) => {
      if (prev && prev.source_host_id && srcHostId && prev.source_host_id !== srcHostId) {
        return null;
      }
      return prev;
    });
    setSelectedTargetIds(new Set());
    setMobileBatchMode(false);
    setBatchDeleteConfirmOpen(false);
  }, [srcHostId]);

  // 当探测目标列表刷新后自动剔除已不存在的选中 ID
  useEffect(() => {
    setSelectedTargetIds((prev) => {
      if (prev.size === 0) return prev;
      const next = pruneSelectedIds(
        prev,
        targets.map((t: any) => t.id)
      );
      return next.size === prev.size ? prev : next;
    });
  }, [targets]);

  // PC 探测目标列表快捷分类筛选与关键字搜索
  const [targetCategoryFilter, setTargetCategoryFilter] = useState<'all' | 'custom' | 'nodes' | 'china'>(() =>
    readPrefString(VIEW_PREF_KEYS.NETWORK_TARGET_CATEGORY, 'all', NETWORK_TARGET_CATEGORIES)
  );
  const [targetSearch, setTargetSearch] = useState('');

  // 持久化保存顶部工具栏及视图偏好，下次打开自动恢复
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_SUB_TAB, subTab);
  }, [subTab]);
  useEffect(() => {
    if (srcHostId) writePrefString(VIEW_PREF_KEYS.NETWORK_SRC_HOST_ID, srcHostId);
  }, [srcHostId]);
  useEffect(() => {
    if (relaySourceHostId) writePrefString(VIEW_PREF_KEYS.NETWORK_RELAY_SOURCE_HOST_ID, relaySourceHostId);
  }, [relaySourceHostId]);
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_PROTO, proto);
  }, [proto]);
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_FAMILY, family);
  }, [family]);
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_METRIC_STAT, selectedMetricStat);
  }, [selectedMetricStat]);
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_CHINA_PROTO, chinaProto);
  }, [chinaProto]);
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_CHINA_CHART_MODE, chinaChartMode);
  }, [chinaChartMode]);
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_GEO_DETAIL_TAB, geoDetailChartTab);
  }, [geoDetailChartTab]);
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_GEO_PIN_CHART_MODE, geoPinChartMode);
  }, [geoPinChartMode]);
  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.NETWORK_TARGET_CATEGORY, targetCategoryFilter);
  }, [targetCategoryFilter]);
  useEffect(() => {
    writePrefTimeRange(VIEW_PREF_KEYS.NETWORK_TIME_RANGE, timeRange);
  }, [timeRange]);
  useEffect(() => {
    writePrefNumber(VIEW_PREF_KEYS.NETWORK_REFRESH_SEC, refreshSec);
  }, [refreshSec]);

  const loadRelayRules = useCallback(async () => {
    setRelayRulesStatus('loading');
    setRelayRulesError('');
    try {
      const res = await apiFetch<{ items: RelayRouteRuleItem[] }>('/api/v1/network/relay-routes');
      setRelayRules(res?.items || []);
      setRelayRulesStatus('ready');
    } catch (e: any) {
      setRelayRulesError(e?.message || '加载全局中继规则失败');
      setRelayRulesStatus('error');
    }
  }, []);

  useEffect(() => {
    loadRelayRules();
  }, [loadRelayRules]);


  const preferredSourceId = useMemo(() => pickDefaultSource(sourceCandidates,
    serverDefaultLoaded ? serverDefaultSourceId : cachedDefault
  )?.id ?? '', [sourceCandidates, serverDefaultLoaded, serverDefaultSourceId, cachedDefault]);

  useEffect(() => {
    if (preferredSourceId && !netHosts.some(h => h.id === srcHostId)) {
      setSrcHostId(preferredSourceId);
    }
    if (agentHosts.length && !agentHosts.some(h => h.id === relaySourceHostId)) {
      setRelaySourceHostId(preferredSourceId || agentHosts[0].id);
    }
  }, [agentHosts, netHosts, srcHostId, relaySourceHostId, preferredSourceId]);

  // 本地缓存可能由另一个标签页写入。每次进入全球视图都要在本页确认一次服务端配置。
  const appliedGlobalDefault = useRef('');
  useEffect(() => {
    if (subTab !== 'global') {
      appliedGlobalDefault.current = '';
      return;
    }
    if (!serverDefaultLoaded || loadedSubTab !== 'global' || !preferredSourceId) return;
    const token = serverDefaultSourceId || '__auto_pek__';
    // 已配置的源可能晚于总览进入主机目录。自动模式下的在线状态波动不应抢走视角。
    const resolved = serverDefaultSourceId && preferredSourceId !== serverDefaultSourceId ? 'pending:' + token : token;
    if (appliedGlobalDefault.current === resolved) return;
    appliedGlobalDefault.current = resolved;
    writePrefString(VIEW_PREF_KEYS.NETWORK_APPLIED_DEFAULT_SRC_ID, token);
    if (!lockSourceNonce && !geoPanelOpen) setSrcHostId(preferredSourceId);
  }, [serverDefaultLoaded, serverDefaultSourceId, preferredSourceId, subTab, loadedSubTab, lockSourceNonce, geoPanelOpen]);

  // 仅在顶栏主动切换 tcp/icmp 时同步联动中国四网协议视图，避免首次挂载覆盖持久化的中国四网协议选择
  const prevProtoRef = useRef(proto);
  useEffect(() => {
    if (prevProtoRef.current === proto) return;
    prevProtoRef.current = proto;
    if (proto === 'tcp' || proto === 'icmp') {
      setChinaProto(proto);
    }
  }, [proto]);

  // 外部目标仅允许 TCP/ICMP
  useEffect(() => {
    if (!newDstHost && newProto === 'tls') {
      setNewProto('tcp');
    }
  }, [newDstHost, newProto]);

  useEffect(() => {
    chinaIspStore.setHoveredCell(null);
  }, [chinaIspStore, srcHostId, effectiveChinaProto]);

  // 四网勾选依赖当前源。全球面板按对端身份续接，跨源固定曲线不受影响。
  const prevSrcRef = useRef(srcHostId);
  const lastChinaSource = useRef<{ id: string; lock: number } | null>(null);
  useEffect(() => {
    prevSrcRef.current = srcHostId;
    if (subTab !== 'china') return;
    if (lastChinaSource.current && lastChinaSource.current.id !== srcHostId) setSelectedLines([]);
    lastChinaSource.current = { id: srcHostId, lock: lockSourceNonce };
  }, [srcHostId, subTab, lockSourceNonce]);

  const compareTargets = useMemo(() => {
    const targets = pinnedLines.map(p => seriesTarget(p.pinKey, p.source_host_id, p));
    for (const card of pinnedChinaHistograms) {
      for (const line of card.lines) {
        if (line.source_host_id) targets.push(seriesTarget(line.dataKey, line.source_host_id, line));
      }
    }
    if (srcHostId && loadedSrcHostId === srcHostId) {
      for (const line of selectedLines) targets.push(seriesTarget(pinnedLineKey(srcHostId, line), srcHostId, line));
    }
    return targets;
  }, [pinnedLines, pinnedChinaHistograms, selectedLines, srcHostId, loadedSrcHostId]);

  const {
    samples: compareData, meta: compareMetaMap, loading: compareLoading, window: compareWindow, error: compareError,
  } = useNetworkSeries({
    scope: 'admin',
    enabled: subTab === 'china' && (!chinaTrendDismissed || pinnedChinaHistograms.length > 0),
    targets: compareTargets,
    window: resolvedWindow,
    rangeKey,
    refreshTick,
  });

  const toggleCompareTarget = useCallback((t: any) => {
    const k = lineKey(t);
    setChinaTraceKey('');
    setChinaDetailChart('trend');
    // 窄屏收起详情后允许连续勾选，点「趋势」再查看多条线路。
    if (!selectedLines.length) setChinaTrendDismissed(false);
    setSelectedLines((prev) => {
      if (prev.some((x) => x.key === k)) {
        return prev.filter((x) => x.key !== k);
      }
      const nextItem: CompareLineMeta = {
        key: k,
        target_id: t.target_id,
        target_name: t.target_name,
        protocol: t.protocol || '',
        family: t.family || '',
        route_mode: t.route_mode || 'direct',
        relay_host_id: t.relay_host_id || '',
      };
      return [...prev, nextItem].slice(0, 12);
    });
  }, [selectedLines.length]);

  // 中国四网端点（电信/联通/移动/教育网，支持同时存在 TCP 与 ICMP 双协议目标）
  const allChinaEntries = useMemo(() => {
    if (loadedSrcHostId !== srcHostId) return [];
    const rankByComposite = new Map<string, any>();
    const rankById = new Map<string, any>();
    (overview?.target_ranking || []).forEach((r: any) => {
      if (r.target_id) {
        const ck = `${r.target_id}|${r.protocol || ''}|${r.family || ''}`;
        if (!rankByComposite.has(ck)) rankByComposite.set(ck, r);
        if (!rankById.has(r.target_id)) rankById.set(r.target_id, r);
      }
    });
    return (targets || [])
      .filter((t: any) => {
        if (t.enabled === false || !isChinaISPTarget(t)) return false;
        if (!chinaISPICMPEnabled && t.protocol === 'icmp') return false;
        return true;
      })
      .flatMap((t: any) => {
        const family = t.address_family || 'ipv4';
        if (family !== 'ipv4' && family !== 'ipv6') return [];
        if (t.protocol !== 'tcp' && t.protocol !== 'icmp') return [];
        if (!t.target_addr || !validProbeAddress(t.target_addr, family, true)) return [];
        if (t.protocol !== 'icmp' && (!Number.isInteger(t.target_port) || t.target_port < 1 || t.target_port > 65535)) return [];
        // 优先使用结构化城市和运营商，旧的自定义目标按名称识别。
        const city = chinaCity(t.iata) ?? chinaCityFromName(t.name);
        const isp = isChinaReturnIspName(t.isp) ? t.isp :
          CHINA_RETURN_ISPS.find(item => t.name?.includes(item.name))?.name ?? (/CERNET/i.test(t.name) ? '教育网' : undefined);
        if (!city || !isp) return [];
        const ck = `${t.id}|${t.protocol || ''}|${family}`;
        const rank = rankByComposite.get(ck) || rankById.get(t.id);
        return [{
          target: t,
          rank,
          meta: { iata: city.iata, cityLabel: city.name, isp },
          lineMeta: {
            target_id: t.id,
            target_name: t.name,
            protocol: t.protocol || rank?.protocol || '',
            family,
            route_mode: t.route_mode || rank?.route_mode || 'direct',
            relay_host_id: t.relay_host_id || rank?.relay_host_id || '',
          },
        }];
      });
  }, [targets, overview, chinaISPICMPEnabled, loadedSrcHostId, srcHostId]);

  const chinaRouteRecords = useMemo(() => {
    const records = new Map<string, ChinaRouteRecord>();
    for (const { rank, lineMeta, meta: { iata, isp } } of allChinaEntries) {
      const family = lineMeta.family === 'ipv6' ? 'ipv6' : 'ipv4';
      const trace = traceMap[`${family}|${iata}|${isp}`];
      const p50 = rank?.p50_ms > 0 ? rank.p50_ms : rank?.mean_ms || 0;
      const key = pinnedLineKey(srcHostId, lineMeta);
      records.set(key, { key, family, protocol: lineMeta.protocol, isp, iata,
        metricMs: metricStat === 'p95' ? rank?.p95_ms || 0 : metricStat === 'max' ? rank?.max_ms || 0 : p50,
        sampleCount: rank?.sample_count || 0, status: rank?.status, p50Ms: p50, p95Ms: rank?.p95_ms, maxMs: rank?.max_ms, lossPct: rank?.loss_pct || 0,
        routeLabel: trace?.route_label, routeDetail: trace?.route_detail, routeTier: trace?.route_tier,
        hopCount: trace?.hop_count, traceSuccess: Boolean(trace?.success), waypoints: trace?.waypoints,
        live: rank?.live, health: rank?.health });
    }
    return records;
  }, [allChinaEntries, traceMap, srcHostId, metricStat]);

  // 完整目标清单返回后清除本源已停用的选线。切源期间及其他观测源的固定线路不受影响。
  useEffect(() => {
    if (!srcHostId || loadedSrcHostId !== srcHostId) return;
    const keep = (source: string, key: string) => source !== srcHostId || chinaRouteRecords.has(key);
    if (subTab === 'china') {
      setSelectedLines(prev => {
        const next = prev.filter(line => chinaRouteRecords.has(pinnedLineKey(srcHostId, line)));
        return next.length === prev.length ? prev : next;
      });
    }
    setPinnedLines(prev => {
      const next = prev.filter(line => keep(line.source_host_id, line.pinKey));
      return next.length === prev.length ? prev : next;
    });
    setPinnedChinaHistograms(prev => {
      if (prev.every(card => card.lines.every(line => keep(line.source_host_id, line.dataKey)))) return prev;
      const next = new Map<string, PinnedHistogramCard>();
      for (const card of prev) {
        const lines = card.lines.filter(line => keep(line.source_host_id, line.dataKey));
        if (!lines.length) continue;
        const pinKey = buildHistogramPinKey(lines.map(line => line.dataKey));
        next.set(pinKey, { ...card, lines, pinKey, title: chinaHistogramTitle(lines) });
      }
      return Array.from(next.values());
    });
  }, [subTab, srcHostId, loadedSrcHostId, chinaRouteRecords]);

  const chinaHasTCP = useMemo(
    () => allChinaEntries.some((x) => x.target.protocol === 'tcp'),
    [allChinaEntries]
  );
  const chinaHasICMP = useMemo(
    () => chinaISPICMPEnabled && allChinaEntries.some((x) => x.target.protocol === 'icmp'),
    [allChinaEntries, chinaISPICMPEnabled]
  );

  // 若当前四网 ICMP 已关闭或仅存在单种协议，自动切到可用协议并剔除已禁用的四网 ICMP 对比卡片
  useEffect(() => {
    if (subTab !== 'china') return;
    if (!chinaISPICMPEnabled && chinaProto === 'icmp') {
      setChinaProto('tcp');
      setSelectedLines((prev) => prev.filter((item) => item.protocol !== 'icmp'));
      return;
    }
    if (chinaProto === 'tcp' && !chinaHasTCP && chinaHasICMP) {
      setChinaProto('icmp');
    } else if (chinaProto === 'icmp' && !chinaHasICMP && chinaHasTCP) {
      setChinaProto('tcp');
    }
  }, [subTab, chinaISPICMPEnabled, chinaProto, chinaHasTCP, chinaHasICMP]);

  // 切换中国四网 TCP/ICMP 时，智能把当前已选的四网对比卡片同步映射到新协议
  const switchChinaProto = useCallback((nextProto: 'tcp' | 'icmp') => {
    setChinaProto(nextProto);
    setSelectedLines((prev) => {
      if (prev.length === 0) return prev;
      const byTargetId = new Map<string, any>();
      allChinaEntries.forEach((e) => byTargetId.set(e.target.id, e));
      const nextEntries = allChinaEntries.filter((e) => e.target.protocol === nextProto);
      const mapped: CompareLineMeta[] = [];
      const seen = new Set<string>();
      for (const item of prev) {
        const orig = byTargetId.get(item.target_id);
        if (!orig) {
          if (!seen.has(item.key)) {
            seen.add(item.key);
            mapped.push(item);
          }
          continue;
        }
        const fam = orig.target.address_family || 'ipv4';
        const match = nextEntries.find(
          (e) =>
            (e.target.address_family || 'ipv4') === fam &&
            e.meta.iata === orig.meta.iata &&
            e.meta.isp === orig.meta.isp
        );
        if (match) {
          const k = lineKey(match.lineMeta);
          if (!seen.has(k)) {
            seen.add(k);
            mapped.push({ key: k, ...match.lineMeta });
          }
        }
      }
      return mapped;
    });
  }, [allChinaEntries]);

  const chinaEntries = useMemo(() => {
    const filtered = allChinaEntries.filter((x) => x.target.protocol === effectiveChinaProto);
    return filtered.length > 0 ? filtered : allChinaEntries;
  }, [allChinaEntries, effectiveChinaProto]);

  const currentSourceName = useMemo(
    () => hostNameMap.get(srcHostId) || overview?.source_host_name || srcHostId,
    [hostNameMap, srcHostId, overview?.source_host_name]
  );

  // 区分首次/切源骨架加载 vs 参数变化/手动刷新的轻提示（后台 15s 自动轮询保持静默不闪烁）
  const pendingSourceName = useMemo(
    () => hostNameMap.get(srcHostId) || (overview?.source_host_id === srcHostId ? overview?.source_host_name : '') || '',
    [hostNameMap, srcHostId, overview?.source_host_id, overview?.source_host_name]
  );
  const isInitialNetLoading = !err && (overview === null || !overviewLoaded);
  const isSwitchingNetSource =
    !err && Boolean(srcHostId && loadedSrcHostId !== srcHostId);
  const showNetSkeleton = !noNetHosts && (isInitialNetLoading || isSwitchingNetSource);
  const isSoftNetRefreshing = overviewLoading && overviewActiveRefresh && !showNetSkeleton;
  const globeLoadingLabel = showNetSkeleton
    ? pendingSourceName
      ? `正在加载 ${pendingSourceName} 拓扑...`
      : '正在加载全球拓扑...'
    : '更新中...';

  // 图表无冗余主标题：`源节点 → 目标名称`（剥离 `(IPV4)` 等重复后缀，协议栈由右侧独立 `TCP · IPv4` 胶囊展示）
  const formatLineLabel = useCallback(
    (
      t: { target_name: string; source_host_name?: string },
      overrideSourceName?: string
    ) => {
      const src = overrideSourceName ?? t.source_host_name ?? currentSourceName;
      return formatChartLineTitle(src, t.target_name);
    },
    [currentSourceName]
  );

  // 原始观测源是固定线路身份的一部分。
  const chinaMetaByTarget = useMemo(
    () => new Map(allChinaEntries.map(entry => [entry.target.id, entry.meta])),
    [allChinaEntries]
  );
  const inferChinaMeta = useCallback(
    (line: { target_id?: string }) => chinaMetaByTarget.get(line.target_id) ?? { iata: '', cityLabel: '', isp: '' },
    [chinaMetaByTarget]
  );

  const chinaTraceChoices = useMemo(() => {
    const choices = new Map<string, ChinaTraceTarget>();
    for (const p of pinnedLines) {
      if (!p.iata || !p.isp || p.source_host_id === srcHostId) continue;
      choices.set(p.pinKey, { lineKey: p.pinKey, sourceHostId: p.source_host_id, sourceHostName: p.source_host_name, protocol: p.protocol,
        iata: p.iata, cityLabel: p.city_label || p.iata, isp: p.isp, family: p.family === 'ipv6' ? 'ipv6' : 'ipv4' });
    }
    for (const { meta, lineMeta } of allChinaEntries) {
      const key = pinnedLineKey(srcHostId, lineMeta);
      choices.set(key, { lineKey: key, sourceHostId: srcHostId, sourceHostName: currentSourceName, protocol: lineMeta.protocol, ...meta,
        family: lineMeta.family === 'ipv6' ? 'ipv6' : 'ipv4' });
    }
    return choices;
  }, [allChinaEntries, pinnedLines, srcHostId, currentSourceName]);
  const chinaTrace = subTab === 'china' ? chinaTraceChoices.get(chinaTraceKey) : undefined;
  const openChinaTrace = useCallback((key: string) => {
    const line = chinaTraceChoices.get(key);
    if (!line) return;
    setChinaSourceTour(false);
    setChinaTrendDismissed(false);
    setChinaTraceKey(key);
    chinaIspStore.setHoveredCell(null);
    if (line.sourceHostId === srcHostId) {
      setChinaFamily(line.family);
      if (isChinaReturnIspName(line.isp)) chinaIspStore.pickIsp(line.isp);
    }
  }, [chinaTraceChoices, srcHostId, chinaIspStore]);
  const updateChinaTrace = useCallback((rec?: NetTraceRecordItem) => {
    if (!rec) return void loadTraces();
    const fam = (rec.family || 'ipv4').toLowerCase();
    const iata = rec.iata.toUpperCase();
    if (rec.source_host_id === prevSrcRef.current) {
      setTraces(prev => ({ sourceId: rec.source_host_id, items: {
        ...(prev.sourceId === rec.source_host_id ? prev.items : {}), [fam + '|' + iata + '|' + rec.isp]: rec,
      } }));
    }
    setPinnedLines(prev => prev.map(p => p.source_host_id === rec.source_host_id && p.family === fam &&
      p.iata === iata && p.isp === rec.isp ? { ...p, trace: rec } : p));
  }, [loadTraces, setTraces]);

  // 按探测目标（target_id / 名称）匹配当前观测源最新的四网路由追踪记录，为图表提供线路标注、完整路径提示和逐跳追踪入口
  const resolveTraceMetaForLine = useCallback(
    (line: { target_id?: string; target_name?: string; family?: string }) => {
      const fam = (line.family || 'ipv4').toLowerCase();
      const { iata, cityLabel, isp } = inferChinaMeta(line);
      if (!iata || !isp) return null;
      const traceRec = traceMap[`${fam}|${iata}|${isp}`] || null;
      if (!traceRec || !traceRec.success) return null;
      const routePath = formatFullRoutePath(traceRec.route_path, traceRec.route_signature, traceRec.route_label);
      if (!routePath) return null;
      return {
        iata,
        cityLabel,
        isp,
        traceRec,
        routePath,
        routeLabel: traceRec.route_label,
        routeTier: traceRec.route_tier,
        routeDetail: traceRec.route_detail,
        onOpenRouteTrace: () => setGeoDetailView('trace'),
      };
    },
    [inferChinaMeta, traceMap]
  );

  const togglePinChinaLine = useCallback(
    (candidate: PinnedChinaLine) => {
      setPinnedLines((prev) => {
        if (prev.some((x) => x.pinKey === candidate.pinKey)) {
          return prev.filter((x) => x.pinKey !== candidate.pinKey);
        }
        if (prev.length >= 8) {
          setMsg('最多同时临时固定 8 条曲线，请先取消一条旧固定');
          return prev;
        }
        return [...prev, candidate];
      });
    },
    []
  );

  // 合并展示给四网 SmokePing / 同屏叠加 / 延迟分布直方图的完整曲线清单（已固定优先 + 当前源新选去重）
  const selectedLineItems: SmokePingLineItem[] = useMemo(() => {
    const out: SmokePingLineItem[] = [];
    const seen = new Set<string>();
    const rankByComposite = new Map<string, any>();
    for (const r of overview?.target_ranking || []) {
      if (r?.target_id) {
        rankByComposite.set(`${r.target_id}|${r.protocol || ''}|${r.family || ''}`, r);
      }
    }

    for (const p of pinnedLines) {
      seen.add(p.pinKey);
      const fam = (p.family || 'ipv4').toLowerCase();
      const liveTrace =
        p.source_host_id === srcHostId && p.iata && p.isp
          ? traceMap[`${fam}|${p.iata}|${p.isp}`] || p.trace || null
          : p.trace || null;
      const routePath =
        liveTrace && liveTrace.success
          ? formatFullRoutePath(liveTrace.route_path, liveTrace.route_signature, liveTrace.route_label)
          : '';
      const relayName = p.relay_host_id ? hostNameMap.get(p.relay_host_id) || '' : '';
      const sMeta = compareMetaMap[p.pinKey];
      const liveRank =
        p.source_host_id === srcHostId
          ? rankByComposite.get(`${p.target_id}|${p.protocol || ''}|${p.family || ''}`)
          : undefined;
      out.push({
        key: p.pinKey,
        label: formatChartLineTitle(p.source_host_name, p.target_name),
        sourceHostId: p.source_host_id,
        sourceHostName: p.source_host_name,
        targetName: cleanTargetName(p.target_name),
        targetIATA: p.iata,
        protocol: p.protocol || 'tcp',
        family: p.family || 'ipv4',
        routeMode: p.route_mode || 'direct',
        relayHostName: relayName,
        routePath: routePath || undefined,
        routeLabel: liveTrace?.success ? liveTrace.route_label : undefined,
        routeTier: liveTrace?.success ? liveTrace.route_tier : undefined,
        routeDetail: liveTrace?.success ? liveTrace.route_detail : undefined,
        incidents: liveRank?.health?.suppressed ? undefined : sMeta?.incidents,
        suppressAlertVisual: Boolean(liveRank?.health?.suppressed),
        baselineP50Ms:
          sMeta?.baselineP50Ms ??
          (liveRank?.health?.baseline_p50_ms > 0 ? liveRank.health.baseline_p50_ms : undefined),
        baselineMadMs:
          sMeta?.baselineMadMs ??
          (typeof liveRank?.health?.baseline_mad_ms === 'number' && liveRank.health.baseline_mad_ms >= 0
            ? liveRank.health.baseline_mad_ms
            : undefined),
        onOpenRouteTrace: chinaTraceChoices.has(p.pinKey) ? () => openChinaTrace(p.pinKey) : undefined,
        pinned: true,
        onTogglePin: () => togglePinChinaLine(p),
        onRemove: () => {
          setPinnedLines((prev) => prev.filter((x) => x.pinKey !== p.pinKey));
          if (p.source_host_id === srcHostId) {
            const lk = lineKey(p);
            setSelectedLines((prev) => prev.filter((x) => x.key !== lk));
          }
        },
        samples: compareData[p.pinKey] || [],
      });
    }

    for (const line of selectedLines) {
      const dk = pinnedLineKey(srcHostId, line);
      if (seen.has(dk)) continue;
      seen.add(dk);
      const tm = resolveTraceMetaForLine(line);
      const meta = inferChinaMeta(line);
      const relayName = line.relay_host_id ? hostNameMap.get(line.relay_host_id) || '' : '';
      const sMeta = compareMetaMap[dk];
      const liveRank = rankByComposite.get(`${line.target_id}|${line.protocol || ''}|${line.family || ''}`);
      const pinCandidate: PinnedChinaLine = {
        pinKey: dk,
        source_host_id: srcHostId,
        source_host_name: currentSourceName,
        target_id: line.target_id,
        target_name: cleanTargetName(line.target_name),
        protocol: line.protocol || 'tcp',
        family: line.family || 'ipv4',
        route_mode: line.route_mode || 'direct',
        relay_host_id: line.relay_host_id,
        iata: tm?.iata || meta.iata || undefined,
        city_label: tm?.cityLabel || meta.cityLabel || undefined,
        isp: tm?.isp || meta.isp || undefined,
        trace: tm?.traceRec || null,
      };
      out.push({
        key: dk,
        label: formatChartLineTitle(currentSourceName, line.target_name),
        sourceHostId: srcHostId,
        sourceHostName: currentSourceName,
        targetName: cleanTargetName(line.target_name),
        targetIATA: tm?.iata || meta.iata || undefined,
        protocol: line.protocol || 'tcp',
        family: line.family || 'ipv4',
        routeMode: line.route_mode || 'direct',
        relayHostName: relayName,
        routePath: tm?.routePath,
        routeLabel: tm?.routeLabel,
        routeTier: tm?.routeTier,
        routeDetail: tm?.routeDetail,
        incidents: liveRank?.health?.suppressed ? undefined : sMeta?.incidents,
        suppressAlertVisual: Boolean(liveRank?.health?.suppressed),
        baselineP50Ms:
          sMeta?.baselineP50Ms ??
          (liveRank?.health?.baseline_p50_ms > 0 ? liveRank.health.baseline_p50_ms : undefined),
        baselineMadMs:
          sMeta?.baselineMadMs ??
          (typeof liveRank?.health?.baseline_mad_ms === 'number' && liveRank.health.baseline_mad_ms >= 0
            ? liveRank.health.baseline_mad_ms
            : undefined),
        onOpenRouteTrace: chinaTraceChoices.has(dk) ? () => openChinaTrace(dk) : undefined,
        pinned: false,
        onTogglePin: () => togglePinChinaLine(pinCandidate),
        onRemove: () => setSelectedLines((prev) => prev.filter((x) => x.key !== line.key)),
        samples: compareData[dk] || [],
      });
    }

    const crossMeta = buildCrossSourceMeta(out.map((item) => item.sourceHostId));
    return out.map((item) => ({
      ...item,
      sourceIATA: item.sourceHostId ? hostIATAMap.get(item.sourceHostId) : undefined,
      crossSourceMode: crossMeta.isCrossSource,
      sourceAccentColor: item.sourceHostId ? crossMeta.colorBySourceId.get(item.sourceHostId) : undefined,
    }));
  }, [
    pinnedLines,
    selectedLines,
    srcHostId,
    currentSourceName,
    traceMap,
    compareData,
    compareMetaMap,
    overview?.target_ranking,
    hostNameMap,
    hostIATAMap,
    resolveTraceMetaForLine,
    openChinaTrace, chinaTraceChoices,
    inferChinaMeta,
    togglePinChinaLine,
  ]);

  // 国内四网当前展示直方图对应的完整线路元数据，用于一键固定整张直方图面板（跨源切源实时同步）
  const activeChinaHistRefs: PinnedHistogramLineRef[] = useMemo(() => {
    const out: PinnedHistogramLineRef[] = [];
    const seen = new Set<string>();
    for (const p of pinnedLines) {
      if (seen.has(p.pinKey)) continue;
      seen.add(p.pinKey);
      const relayName = p.relay_host_id ? hostNameMap.get(p.relay_host_id) || '' : '';
      out.push({
        dataKey: p.pinKey,
        source_host_id: p.source_host_id,
        source_host_name: p.source_host_name,
        source_iata: hostIATAMap.get(p.source_host_id),
        target_id: p.target_id,
        target_name: cleanTargetName(p.target_name),
        target_iata: p.iata,
        protocol: p.protocol || 'tcp',
        family: p.family || 'ipv4',
        route_mode: p.route_mode || 'direct',
        relay_host_id: p.relay_host_id,
        relay_host_name: relayName || undefined,
      });
    }
    for (const line of selectedLines) {
      const dk = pinnedLineKey(srcHostId, line);
      if (seen.has(dk)) continue;
      seen.add(dk);
      const tm = resolveTraceMetaForLine(line);
      const meta = inferChinaMeta(line);
      const relayName = line.relay_host_id ? hostNameMap.get(line.relay_host_id) || '' : '';
      out.push({
        dataKey: dk,
        source_host_id: srcHostId,
        source_host_name: currentSourceName,
        source_iata: hostIATAMap.get(srcHostId),
        target_id: line.target_id,
        target_name: cleanTargetName(line.target_name),
        target_iata: tm?.iata || meta.iata || undefined,
        protocol: line.protocol || 'tcp',
        family: line.family || 'ipv4',
        route_mode: line.route_mode || 'direct',
        relay_host_id: line.relay_host_id,
        relay_host_name: relayName || undefined,
      });
    }
    return out;
  }, [
    pinnedLines,
    selectedLines,
    srcHostId,
    currentSourceName,
    hostNameMap,
    hostIATAMap,
    resolveTraceMetaForLine,
    inferChinaMeta,
  ]);

  const activeChinaHistPinKey = useMemo(
    () => buildHistogramPinKey(activeChinaHistRefs.map((r) => r.dataKey)),
    [activeChinaHistRefs]
  );

  const isActiveChinaHistPinned = useMemo(
    () => Boolean(activeChinaHistPinKey && pinnedChinaHistograms.some((c) => c.pinKey === activeChinaHistPinKey)),
    [activeChinaHistPinKey, pinnedChinaHistograms]
  );

  const handleTogglePinChinaHistogram = useCallback(
    (snap: HistogramPinSnapshot) => {
      if (!activeChinaHistPinKey || activeChinaHistRefs.length === 0) return;
      setPinnedChinaHistograms((prev) => {
        if (prev.some((c) => c.pinKey === activeChinaHistPinKey)) {
          return prev.filter((c) => c.pinKey !== activeChinaHistPinKey);
        }
        if (prev.length >= 6) {
          setMsg('最多同时固定 6 张四网延迟直方图，请先取消一张旧固定');
          return prev;
        }
        const title = chinaHistogramTitle(activeChinaHistRefs);
        return [
          ...prev,
          {
            pinKey: activeChinaHistPinKey,
            title,
            lines: activeChinaHistRefs,
            bucketMode: snap.bucketMode,
            tailMode: snap.tailMode,
            manualClipRange: snap.manualClipRange ?? null,
            pinnedAt: Date.now(),
          },
        ];
      });
    },
    [activeChinaHistPinKey, activeChinaHistRefs]
  );

  const handleUnpinChinaHistogram = useCallback((pinKey: string) => {
    setPinnedChinaHistograms((prev) => prev.filter((c) => c.pinKey !== pinKey));
  }, []);

  const handleUpdateChinaHistogramSettings = useCallback((pinKey: string, snap: HistogramPinSnapshot) => {
    setPinnedChinaHistograms((prev) =>
      prev.map((c) =>
        c.pinKey === pinKey
          ? {
              ...c,
              bucketMode: snap.bucketMode,
              tailMode: snap.tailMode,
              manualClipRange: snap.manualClipRange ?? null,
            }
          : c
      )
    );
  }, []);

  const [applyingChina, setApplyingChina] = useState(false);
  const chinaSourceId = netHosts.find(h => h.id === srcHostId)?.id;
  const hasChinaTemplate = chinaTargetCount !== null && chinaTargetCount > 0;
  const applyChinaISP = async () => {
    if (!chinaSourceId || !hasChinaTemplate || applyingChina) return;
    setApplyingChina(true);
    setChinaSourceTour(false);
    setErr('');
    setMsg('');
    try {
      const res = await apiFetch<{ added: number; updated: number; removed: number }>(`/api/v1/network/china-isp/${encodeURIComponent(chinaSourceId)}`, { method: 'POST' });
      const detail = `已应用至 ${currentSourceName}，新增 ${res.added} · 更新 ${res.updated} · 移除 ${res.removed}`;
      notify.success('四网目标已应用', detail);
      if (prevSrcRef.current !== chinaSourceId) return;
      setMsg(`四网目标${detail}`);
      clearOverview();
      setSubTab(tab => tab === 'targets' ? 'china' : tab);
      refreshNetwork();
    } catch (e: any) {
      const errText = e.message || '应用四网目标失败';
      if (prevSrcRef.current === chinaSourceId) setErr(errText);
      notify.error('应用四网目标失败', errText);
    } finally {
      setApplyingChina(false);
    }
  };

  const resetTargetForm = () => {
    setEditingTarget(null);
    setTargetError('');
    setNewName('');
    setNewDstHost('');
    setNewAddr('');
    setNewPort('');
    setNewProto('tcp');
    setNewFamily('ipv4');
    setNewAcceptRST(false);
  };

  const handleSelectTargetDstHost = (id: string) => {
    setNewDstHost(id);
    if (!id) {
      if (newProto === 'tls') setNewProto('tcp');
      return;
    }
    if (!editingTarget) {
      const dstObj = hosts.find((h) => h.id === id);
      if (dstObj?.inbound?.enabled) {
        setNewProto('tls');
      }
    }
  };

  const openAddTargetSheet = () => {
    resetTargetForm();
    setErr('');
    setMobileAddTargetOpen(true);
  };

  const startEditTarget = (t: any, openMobileSheet = false) => {
    setEditingTarget(t);
    setTargetError('');
    setNewDstHost(t.target_host_id || '');
    setNewName(t.name || '');
    setNewAddr(t.target_host_id ? '' : t.target_addr || '');
    const protoVal = (t.protocol === 'tls' || t.protocol === 'icmp' ? t.protocol : 'tcp') as 'tls' | 'tcp' | 'icmp';
    setNewProto(protoVal);
    setNewPort(!t.target_host_id && protoVal !== 'icmp' && t.target_port ? String(t.target_port) : '');
    setNewFamily(t.address_family === 'ipv6' ? 'ipv6' : 'ipv4');
    setNewAcceptRST(protoVal === 'tcp' && Boolean(t.accept_rst));
    setErr('');
    setMsg('');
    if (openMobileSheet) {
      setMobileAddTargetOpen(true);
    }
  };

  const dstHost = newDstHost ? agentHosts.find(h => h.id === newDstHost && h.status !== 'retired') : undefined;
  const inbound = dstHost?.inbound;
  const targetAddr = newDstHost
    ? (inbound?.enabled && inbound.advertise_host?.trim()) || dstHost?.address?.trim() || ''
    : newAddr.trim();
  const targetPort = newDstHost
    ? (inbound?.enabled ? String(inbound.advertise_port || inbound.listen_port || '') : '')
    : newPort.trim();

  const addTarget = async (e: React.FormEvent) => {
    e.preventDefault();
    if (addingTarget) return;
    setTargetError('');
    setErr('');
    setMsg('');

    const targetSourceHostId = editingTarget?.source_host_id || srcHostId;
    if (!targetSourceHostId || !netHosts.some(h => h.id === targetSourceHostId)) {
      setTargetError('请先选择已开启网络探测的观测源');
      return;
    }
    if (newDstHost && !dstHost) {
      setTargetError('目标节点不可用，请重新选择');
      return;
    }
    if (!newDstHost && newProto === 'tls') {
      setTargetError('自定义外部目标仅支持 TCP 或 ICMP 探测');
      return;
    }
    if (newDstHost && newProto !== 'icmp' && !inbound?.enabled) {
      setTargetError('请先在目标节点开启入站并配置地址和端口');
      return;
    }
    if (!targetAddr || !validProbeAddress(targetAddr, 'auto', true)) {
      setTargetError(newDstHost ? '请先在目标节点配置有效的入站地址' : '请填写有效的域名或 IP，地址中不含端口');
      return;
    }
    const families: Array<'ipv4' | 'ipv6'> = newFamily === 'dual' ? ['ipv4', 'ipv6'] : [newFamily];
    if (!families.every(family => validProbeAddress(targetAddr, family, true))) {
      setTargetError(newFamily === 'dual' ? '双栈探测请填写支持 IPv4 和 IPv6 的域名' : '目标 IP 与所选协议族不匹配');
      return;
    }
    const portNum = newProto === 'icmp' ? 0 : Number(targetPort);
    if (newProto !== 'icmp' && (!/^\d+$/.test(targetPort) || !Number.isInteger(portNum) || portNum < 1 || portNum > 65535)) {
      setTargetError(newDstHost ? '请先在目标节点配置有效的入站端口（1–65535）' : 'TCP 端口必须为 1–65535 的整数');
      return;
    }

    setAddingTarget(true);
    try {
      const target = {
        name: newName.trim() || dstHost?.name || targetAddr,
        source_host_id: targetSourceHostId,
        target_host_id: newDstHost,
        target_addr: targetAddr,
        target_port: newProto === 'icmp' ? undefined : portNum,
        protocol: newProto,
        accept_rst: newProto === 'tcp' && newAcceptRST,
      };
      if (editingTarget) {
        await apiFetch(`/api/v1/network/targets/${editingTarget.id}`, {
          method: 'PUT',
          body: JSON.stringify({ ...editingTarget, ...target, address_family: families[0] }),
        });
        resetTargetForm();
        setMobileAddTargetOpen(false);
        setMsg('探测目标已更新并热推送至观测源 Agent');
        notify.success('探测目标已更新', '已热推送至观测源 Agent');
      } else {
        for (const fam of families) {
          await apiFetch('/api/v1/network/targets', {
            method: 'POST',
            body: JSON.stringify({
              ...target,
              address_family: fam,
              route_mode: 'direct',
              relay_host_id: '',
              enabled: true,
            }),
          });
        }
        setNewName('');
        setNewAddr('');
        setNewPort('');
        setNewAcceptRST(false);
        setMobileAddTargetOpen(false);
        const addMsg =
          families.length === 2
            ? '已同时添加 IPv4 + IPv6 探测目标并热推送至观测源 Agent'
            : '探测目标已添加并热推送至观测源 Agent';
        setMsg(addMsg);
        notify.success(families.length === 2 ? '已添加双栈探测目标' : '探测目标已添加', '已热推送至观测源 Agent');
      }
      refreshNetwork();
    } catch (ex: any) {
      const errText = ex.message || (editingTarget ? '更新探测目标失败' : '添加探测目标失败');
      setTargetError(errText);
      notify.error(editingTarget ? '更新探测目标失败' : '添加探测目标失败', errText);
    } finally {
      setAddingTarget(false);
    }
  };

  const executeDeleteTarget = async (t: any) => {
    setErr('');
    try {
      await apiFetch(`/api/v1/network/targets/${t.id}`, { method: 'DELETE' });
      if (editingTarget?.id === t.id) {
        resetTargetForm();
      }
      setMobileDeleteTarget(null);
      refreshNetwork();
      notify.success('已删除探测目标', t.name ? `「${t.name}」已停止探测` : undefined);
    } catch (ex: any) {
      const errText = ex.message || '删除探测目标失败';
      setErr(errText);
      notify.error('删除探测目标失败', errText);
      throw ex;
    }
  };

  const deleteTarget = (t: any) => {
    setMobileDeleteTarget(t);
  };

  const executeBatchDeleteTargets = async () => {
    if (batchDeleting || selectedTargetIds.size === 0) return;
    const ids = Array.from(selectedTargetIds);
    setErr('');
    setMsg('');
    setBatchDeleting(true);
    try {
      const res = await apiFetch<{ deleted?: number }>('/api/v1/network/targets/batch-delete', {
        method: 'POST',
        body: JSON.stringify({ ids }),
      });
      if (editingTarget && selectedTargetIds.has(editingTarget.id)) {
        resetTargetForm();
      }
      setSelectedTargetIds(new Set());
      setBatchDeleteConfirmOpen(false);
      setMobileBatchMode(false);
      refreshNetwork();
      const count = typeof res?.deleted === 'number' ? res.deleted : ids.length;
      setMsg(`已批量删除 ${count} 条探测目标并热推送至观测源 Agent`);
      notify.success(`已批量删除 ${count} 条探测目标`, '已热推送至观测源 Agent');
    } catch (ex: any) {
      const errText = ex.message || '批量删除探测目标失败';
      setErr(errText);
      notify.error('批量删除探测目标失败', errText);
      throw ex;
    } finally {
      setBatchDeleting(false);
    }
  };

  // 保留完整直连数据供中继等视图计算参考延迟。
  const allDirectTargets = useMemo(
    () =>
      (overview?.target_ranking || []).filter(
        (t: any) => (t.route_mode || 'direct') !== 'relay' && !t.relay_host_id
      ),
    [overview]
  );

  const isChinaPoint = useMemo(() => chinaPointMatcher(targets ?? []), [targets]);
  const rankedDirectTargets = useMemo(() => {
    const list: any[] = [...allDirectTargets];
    list.sort((a, b) => {
      const aVal = pickMetric(a);
      const bVal = pickMetric(b);
      const aBad = isProbeTimeout(aVal, a.loss_pct, a.status);
      const bBad = isProbeTimeout(bVal, b.loss_pct, b.status);
      if (aBad !== bBad) return aBad ? 1 : -1;
      if (aVal !== bVal) return aVal - bVal;
      return (a.loss_pct || 0) - (b.loss_pct || 0);
    });
    return list;
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [allDirectTargets, metricStat]);

  // 先筛线路，再选同城代表点。全量健康告警及用户固定的对比曲线不随地图开关消失。
  const sortedTargets = useMemo(() => showChinaPoints
    ? rankedDirectTargets
    : rankedDirectTargets.filter(t => !isChinaPoint(t)), [rankedDirectTargets, showChinaPoints, isChinaPoint]);

  // 按当前所选指标（P50 / P95 / MAX）归并每个地区的独立物理节点列表；
  // 同时保留原始双栈条目 mapEntries 供 3D 地球弹窗按物理节点去重后同行展示 IPv4 / IPv6 延迟。
  const regionTargetClusters = useMemo(() => {
    const clusterMap = new Map<string, { best: any; nodes: any[]; mapEntries: any[]; seenNodes: Set<string> }>();
    const ordered: Array<{ best: any; nodes: any[]; mapEntries: any[] }> = [];
    for (const t of sortedTargets) {
      const iataKey = (t.iata || '').trim().toUpperCase();
      const cityKey = (t.city || '').trim();
      const coordKey = (t.lat || t.lon) ? `${Number(t.lat || 0).toFixed(2)},${Number(t.lon || 0).toFixed(2)}` : '';
      const groupKey = iataKey || cityKey || coordKey || lineKey(t);
      const nk = targetNodeKey(t);
      let entry = clusterMap.get(groupKey);
      if (!entry) {
        entry = { best: t, nodes: [t], mapEntries: [t], seenNodes: new Set([nk]) };
        clusterMap.set(groupKey, entry);
        ordered.push(entry);
      } else {
        entry.mapEntries.push(t);
        if (!entry.seenNodes.has(nk)) {
          entry.seenNodes.add(nk);
          entry.nodes.push(t);
        }
      }
    }
    return ordered;
  }, [sortedTargets]);

  const bestTargetsByRegion = useMemo(
    () => regionTargetClusters.map((c) => c.best),
    [regionTargetClusters]
  );

  // 为中继设置地图提供源节点到各目标 Agent 的直连参考延迟（不受全球看板范围筛选影响）
  const directLatencyByHostId = useMemo(() => {
    const m: Record<string, { meanMs: number; lossPct: number }> = {};
    if (srcHostId !== relaySourceHostId) return m;
    for (const t of allDirectTargets) {
      const refMs = Number(t.p50_ms > 0 ? t.p50_ms : t.mean_ms || 0);
      if (t.target_host_id && refMs > 0) {
        const cur = m[t.target_host_id];
        if (!cur || refMs < cur.meanMs) {
          m[t.target_host_id] = { meanMs: refMs, lossPct: t.loss_pct || 0 };
        }
      }
    }
    return m;
  }, [allDirectTargets, srcHostId, relaySourceHostId]);

  const sortedCities = useMemo(() => {
    if (bestTargetsByRegion.length > 0) {
      return bestTargetsByRegion.filter((t: any) => (t.city || t.iata));
    }
    const list: any[] = (overview?.city_ranking || []).filter((t: any) => showChinaPoints || !isChinaPoint(t));
    list.sort((a, b) => {
      const aVal = pickMetric(a);
      const bVal = pickMetric(b);
      const aBad = isProbeTimeout(aVal, a.loss_pct, a.status);
      const bBad = isProbeTimeout(bVal, b.loss_pct, b.status);
      if (aBad !== bBad) return aBad ? 1 : -1;
      if (aVal !== bVal) return aVal - bVal;
      return (a.loss_pct || 0) - (b.loss_pct || 0);
    });
    return list;
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [bestTargetsByRegion, overview, showChinaPoints, isChinaPoint, metricStat]);

  // PC 探测目标页分类计数与筛选结果
  const { targetFilterCounts, filteredPcTargets } = useMemo(() => {
    const counts = { all: targets.length, custom: 0, nodes: 0, china: 0 };
    const q = targetSearch.trim().toLowerCase();
    const list: any[] = [];
    for (const t of targets) {
      const isChina = t.category === 'china_isp' || t.region === 'CN';
      const isNode = !isChina && Boolean(t.target_host_id);
      const isCustom = !isChina && !t.target_host_id;
      if (isChina) counts.china++;
      else if (isNode) counts.nodes++;
      else if (isCustom) counts.custom++;

      if (targetCategoryFilter === 'china' && !isChina) continue;
      if (targetCategoryFilter === 'nodes' && !isNode) continue;
      if (targetCategoryFilter === 'custom' && !isCustom) continue;

      if (q) {
        const hay = [
          t.name,
          t.target_addr,
          hostNameMap.get(t.target_host_id),
          t.protocol,
          t.address_family,
          t.iata,
          t.isp,
        ]
          .filter(Boolean)
          .join(' ')
          .toLowerCase();
        if (!hay.includes(q)) continue;
      }
      list.push(t);
    }
    return { targetFilterCounts: counts, filteredPcTargets: list };
  }, [targets, targetCategoryFilter, targetSearch, hostNameMap]);

  const pcVisibleTargetIds = useMemo(() => filteredPcTargets.map((t: any) => t.id), [filteredPcTargets]);
  const pcSelectionSummary = useMemo(
    () => computeSelectionSummary(selectedTargetIds, pcVisibleTargetIds),
    [selectedTargetIds, pcVisibleTargetIds]
  );
  const allTargetIds = useMemo(() => targets.map((t: any) => t.id), [targets]);
  const mobileSelectionSummary = useMemo(
    () => computeSelectionSummary(selectedTargetIds, allTargetIds),
    [selectedTargetIds, allTargetIds]
  );
  const batchDeletePreview = useMemo(
    () => buildBatchDeletePreview(targets, selectedTargetIds, 6),
    [targets, selectedTargetIds]
  );

  // W-16：稳定传给 WorldGeoMap 的引用
  const chinaFamilyStats = useMemo(() => {
    let v4Total = 0;
    let v6Total = 0;
    let v4Selected = 0;
    let v6Selected = 0;
    const selSet = new Set(selectedLines.map((s) => s.key));
    for (const x of chinaEntries) {
      const fam = x.target.address_family === 'ipv6' ? 'ipv6' : 'ipv4';
      const isSel = selSet.has(lineKey(x.lineMeta));
      if (fam === 'ipv6') {
        v6Total++;
        if (isSel) v6Selected++;
      } else {
        v4Total++;
        if (isSel) v4Selected++;
      }
    }
    return { v4Total, v6Total, v4Selected, v6Selected };
  }, [chinaEntries, selectedLines]);

  const effectiveChinaFamily: 'ipv4' | 'ipv6' = useMemo(() => {
    if (chinaFamily === 'ipv6' && chinaFamilyStats.v6Total === 0 && chinaFamilyStats.v4Total > 0) {
      return 'ipv4';
    }
    if (chinaFamily === 'ipv4' && chinaFamilyStats.v4Total === 0 && chinaFamilyStats.v6Total > 0) {
      return 'ipv6';
    }
    return chinaFamily;
  }, [chinaFamily, chinaFamilyStats.v4Total, chinaFamilyStats.v6Total]);

  const { availableChinaIsps, chinaIspHealthMap } = useMemo(() => {
    const familyEntries = chinaEntries.filter(entry => entry.lineMeta.family === effectiveChinaFamily);
    const availableChinaIsps: ChinaReturnISP[] = [];
    const chinaIspHealthMap: Partial<Record<ChinaReturnISP, LinkHealthState>> = {};
    for (const { name } of CHINA_RETURN_ISPS) {
      const entries = familyEntries.filter(entry => entry.meta.isp === name);
      if (!entries.length) continue;
      availableChinaIsps.push(name);
      const states = entries.flatMap(entry =>
        entry.rank?.health?.state ? [effectiveAlertState(entry.rank.health)] : []
      );
      if (states.length) chinaIspHealthMap[name] = pickWorstHealthState(states);
    }
    return { availableChinaIsps, chinaIspHealthMap };
  }, [chinaEntries, effectiveChinaFamily]);

  const handleFocusChinaHealthGroup = useCallback(
    (group: HealthGroupItem, primaryIsp?: string) => {
      const candidate =
        (isChinaReturnIspName(primaryIsp) && primaryIsp) ||
        (group.isps || []).find((isp): isp is ChinaReturnISP => isChinaReturnIspName(isp)) ||
        (group.scope === 'isp' && isChinaReturnIspName(group.key) ? group.key : undefined);
      if (candidate) {
        chinaIspStore.pickIsp(candidate);
      }
    },
    [chinaIspStore]
  );

  const handleCompareChinaHealthGroup = useCallback(
    (members: string[], group: HealthGroupItem) => {
      if (!members || members.length === 0) return;
      const wantFam = group.family === 'ipv6' ? 'ipv6' : group.family === 'ipv4' ? 'ipv4' : effectiveChinaFamily;
      const wantProto = String(group.protocol || effectiveChinaProto || 'tcp').toLowerCase();
      const matchedMetas: any[] = [];
      const seenKey = new Set<string>();
      for (const tid of members) {
        const entry =
          allChinaEntries.find(
            (e) =>
              e.target.id === tid &&
              (e.target.address_family === 'ipv6' ? 'ipv6' : 'ipv4') === wantFam &&
              String(e.target.protocol || 'tcp').toLowerCase() === wantProto
          ) ||
          chinaEntries.find(
            (e) =>
              e.target.id === tid &&
              (e.target.address_family === 'ipv6' ? 'ipv6' : 'ipv4') === wantFam
          ) ||
          allChinaEntries.find((e) => e.target.id === tid);
        if (!entry) continue;
        const k = lineKey(entry.lineMeta);
        if (seenKey.has(k)) continue;
        seenKey.add(k);
        matchedMetas.push(entry.lineMeta);
      }
      if (matchedMetas.length === 0) return;
      const pinSet = new Set(pinnedLines.map((p) => p.pinKey));
      setSelectedLines((prev) => {
        const next = prev.slice();
        const existing = new Set(next.map((x) => x.key));
        for (const lm of matchedMetas) {
          const k = lineKey(lm);
          if (existing.has(k) || (srcHostId && pinSet.has(pinnedLineKey(srcHostId, lm)))) continue;
          existing.add(k);
          next.push({
            key: k,
            target_id: lm.target_id,
            target_name: lm.target_name,
            protocol: lm.protocol || '',
            family: lm.family || '',
            route_mode: lm.route_mode || 'direct',
            relay_host_id: lm.relay_host_id || '',
          });
        }
        return next.slice(0, 12);
      });
      setChinaTraceKey('');
      setChinaDetailChart('trend');
      setChinaTrendDismissed(false);
    },
    [effectiveChinaFamily, effectiveChinaProto, allChinaEntries, chinaEntries, pinnedLines, srcHostId]
  );

  const handleSwitchChinaFamily = useCallback((next: 'ipv4' | 'ipv6') => {
    chinaIspStore.setHoveredCell(null);
    setChinaTraceKey('');
    setChinaFamily(next);
  }, [chinaIspStore]);

  // 只要四网延迟趋势图从隐藏进入展示态，自动暂停运营商自动播放并聚焦当前最新同源线路运营商（用户仍可随时手动点击开启）
  const isChinaTrendShown =
    subTab === 'china' &&
    (selectedLineItems.length > 0 || pinnedChinaHistograms.length > 0) &&
    !chinaTrendDismissed;
  const prevChinaTrendShownRef = useRef<boolean>(false);
  useEffect(() => {
    const wasShown = prevChinaTrendShownRef.current;
    prevChinaTrendShownRef.current = isChinaTrendShown;
    if (isChinaTrendShown && !wasShown) {
      let focusIsp: ChinaReturnISP | null = null;
      for (let i = selectedLineItems.length - 1; i >= 0; i--) {
        const it = selectedLineItems[i];
        if (it.sourceHostId && srcHostId && it.sourceHostId !== srcHostId) continue;
        const parsed = chinaRouteRecords.get(it.key);
        if (parsed && parsed.family === effectiveChinaFamily) {
          focusIsp = parsed.isp;
          break;
        }
      }
      if (focusIsp) {
        chinaIspStore.pickIsp(focusIsp);
      } else {
        chinaIspStore.setAutoCycle(false);
      }
    } else if (!isChinaTrendShown && wasShown) {
      chinaIspStore.setHoveredCell(null);
    }
  }, [isChinaTrendShown, selectedLineItems, srcHostId, effectiveChinaFamily, chinaIspStore, chinaRouteRecords]);

  // 悬停延迟趋势卡片、图例或直方图统计行时，联动高亮地球对应路径并淡化其余路径
  const handleHoverChinaTrendLine = useCallback(
    (line: SmokePingLineItem | null) => {
      if (!line) {
        chinaIspStore.setHoveredCell(null);
        return;
      }
      if (line.sourceHostId && srcHostId && line.sourceHostId !== srcHostId) {
        chinaIspStore.setHoveredCell(null);
        return;
      }
      const parsed = chinaRouteRecords.get(line.key);
      if (parsed && parsed.family === effectiveChinaFamily) {
        chinaIspStore.setHoveredCell({ family: parsed.family, isp: parsed.isp, iata: parsed.iata });
      } else {
        chinaIspStore.setHoveredCell(null);
      }
    },
    [srcHostId, effectiveChinaFamily, chinaIspStore, chinaRouteRecords]
  );

  const handleHoverChinaTrendLineKey = useCallback(
    (key: string | null) => {
      if (!key) {
        chinaIspStore.setHoveredCell(null);
        return;
      }
      const matched = selectedLineItems.find((it) => it.key === key) || null;
      handleHoverChinaTrendLine(matched);
    },
    [selectedLineItems, handleHoverChinaTrendLine, chinaIspStore]
  );

  const chinaGlobeSource = useMemo(() => {
    const curHost = hosts.find((h) => h.id === srcHostId);
    const ovMatchesSrc = Boolean(overview && (!srcHostId || overview.source_host_id === srcHostId));
    const name = curHost?.name || (ovMatchesSrc ? overview?.source_host_name : '') || '';
    if (!name) return undefined;
    const hostLat = Number(curHost?.lat ?? 0);
    const hostLon = Number(curHost?.lon ?? 0);
    const hasHostCoord =
      Number.isFinite(hostLat) && Number.isFinite(hostLon) && (hostLat !== 0 || hostLon !== 0);
    const ovLat = ovMatchesSrc ? Number(overview?.source_lat ?? 0) : 0;
    const ovLon = ovMatchesSrc ? Number(overview?.source_lon ?? 0) : 0;
    const hasOvCoord =
      ovMatchesSrc && Number.isFinite(ovLat) && Number.isFinite(ovLon) && (ovLat !== 0 || ovLon !== 0);
    return {
      id: srcHostId,
      name,
      iata: curHost?.iata || undefined,
      lat: hasHostCoord ? hostLat : hasOvCoord ? ovLat : 0,
      lon: hasHostCoord ? hostLon : hasOvCoord ? ovLon : 0,
    };
  }, [
    hosts,
    srcHostId,
    overview?.source_host_id,
    overview?.source_host_name,
    overview?.source_lat,
    overview?.source_lon,
  ]);

  const chinaCatalog = useMemo(() => chinaGlobeSource && ({
    source: chinaGlobeSource, routes: Array.from(chinaRouteRecords.values()), awaitingTrace,
  }), [chinaGlobeSource, chinaRouteRecords, awaitingTrace]);
  const [hiddenChinaLines, setHiddenChinaLines] = useState<ReadonlySet<string>>(() => new Set());
  // 地图选线同步排除已撤销目标，避免沿用已缓存的旧路线。
  const chinaChartRoutes = useMemo<ChinaChartRoute[]>(() => [
    ...pinnedChinaHistograms.flatMap(card => card.lines.map(line => ({ key: line.dataKey, sourceHostId: line.source_host_id }))),
    ...selectedLineItems.map(line => ({ key: line.key, sourceHostId: line.sourceHostId, sourceAccentColor: line.crossSourceMode ? line.sourceAccentColor : undefined,
      onOpenRouteTrace: line.onOpenRouteTrace, onRemove: line.onRemove,
      hidden: chinaChartMode === 'overlay' && hiddenChinaLines.has(line.key) })),
  ].filter(line => loadedSrcHostId !== srcHostId || line.sourceHostId !== srcHostId || chinaRouteRecords.has(line.key)),
  [selectedLineItems, pinnedChinaHistograms, chinaChartMode, hiddenChinaLines, loadedSrcHostId, srcHostId, chinaRouteRecords]);
  const analysisLines = useMemo(() => chinaTrace ? [
    ...chinaChartRoutes.map(line => ({ ...line, hidden: true })),
    { key: chinaTrace.lineKey, sourceHostId: chinaTrace.sourceHostId, onOpenRouteTrace: () => openChinaTrace(chinaTrace.lineKey) },
  ] : chinaChartRoutes, [chinaTrace, chinaChartRoutes, openChinaTrace]);
  const chinaAnalysisRoutes = useChinaRouteSelection(analysisLines, chinaCatalog);

  const mapSource = useMemo(() => {
    const curHost = hosts.find((h) => h.id === srcHostId);
    const ovMatchesSrc = Boolean(overview && (!srcHostId || overview.source_host_id === srcHostId));
    const name = curHost?.name || (ovMatchesSrc ? overview?.source_host_name : '') || '';
    if (!name) return undefined;
    const hostLat = Number(curHost?.lat ?? 0);
    const hostLon = Number(curHost?.lon ?? 0);
    const hasHostCoord =
      Number.isFinite(hostLat) && Number.isFinite(hostLon) && (hostLat !== 0 || hostLon !== 0);
    const ovLat = ovMatchesSrc ? Number(overview?.source_lat ?? 0) : 0;
    const ovLon = ovMatchesSrc ? Number(overview?.source_lon ?? 0) : 0;
    const hasOvCoord =
      ovMatchesSrc && Number.isFinite(ovLat) && Number.isFinite(ovLon) && (ovLat !== 0 || ovLon !== 0);
    return {
      id: srcHostId || undefined,
      name,
      iata: curHost?.iata || undefined,
      lat: hasHostCoord ? hostLat : hasOvCoord ? ovLat : 0,
      lon: hasHostCoord ? hostLon : hasOvCoord ? ovLon : 0,
    };
  }, [
    hosts,
    srcHostId,
    overview?.source_host_id,
    overview?.source_host_name,
    overview?.source_lat,
    overview?.source_lon,
  ]);

  // 点击全球 3D 地球城市点 → 展开节点浮窗 → 点击确定切换观测源（顶部下拉仍可直接切源）
  const geoSourceHealthById = useMemo(() => {
    const map = new Map<string, { worst_state?: LinkHealthState; alert_count?: number }>();
    for (const bn of backboneData?.nodes || []) {
      if (bn?.suppressed || bn?.health?.suppressed) continue;
      if (bn?.id && (bn.worst_state || (bn.alert_count && bn.alert_count > 0))) {
        map.set(bn.id, { worst_state: bn.worst_state, alert_count: bn.alert_count });
      }
    }
    const ovMatchesSrc = Boolean(srcHostId && overview?.source_host_id === srcHostId);
    if (ovMatchesSrc && Array.isArray(overview?.target_ranking) && overview.target_ranking.length > 0) {
      let alertCnt = 0;
      const states: Array<LinkHealthState | string | undefined> = [];
      for (const r of overview.target_ranking) {
        if ((r.route_mode || 'direct') === 'relay' || r.relay_host_id) continue;
        const st = effectiveAlertState(r?.health);
        if (st !== 'unknown') states.push(st);
        if (isSevereState(st)) alertCnt++;
      }
      if (states.length > 0) {
        const worst = pickWorstHealthState(states);
        map.set(srcHostId, { worst_state: worst, alert_count: alertCnt });
      }
    }
    return map;
  }, [backboneData?.nodes, srcHostId, overview?.source_host_id, overview?.target_ranking]);

  const handleJumpAdminChinaNet = useCallback((hostId: string) => {
    if (!hostId) return;
    pickSourceManually(hostId);
    setSubTab('china');
  }, [pickSourceManually]);

  const geoSourcePicker = useMemo<WorldGeoSourcePickerConfig>(
    () => ({
      availableSources: netHosts.map((h) => {
        const sh = geoSourceHealthById.get(h.id);
        const isDomestic =
          String(h.region || '').toUpperCase() === 'HOME' ||
          String(h.region || '').toUpperCase() === 'CN' ||
          isChinaMainlandGatewaySource(h);
        return {
          id: h.id,
          name: h.name,
          region: h.region, countryCode: h.country_code,
          iata: (h.iata || '').trim().toUpperCase() || undefined,
          lat: h.lat || undefined,
          lon: h.lon || undefined,
          worst_state: sh?.worst_state ?? (h.worst_state as LinkHealthState | undefined),
          alert_count:
            sh?.alert_count ?? (typeof h.alert_count === 'number' ? h.alert_count : undefined),
          hasChinaNet: !isDomestic,
        };
      }),
      activeSourceId: srcHostId,
      onSelectSource: pickGlobalSource,
    }),
    [netHosts, srcHostId, geoSourceHealthById, pickGlobalSource]
  );

  const mapPoints: GeoNodePoint[] = useMemo(() => {
    const toPoint = (t: any): GeoNodePoint => ({
      id: lineKey(t),
      targetId: t.target_id,
      targetHostId: t.target_host_id,
      traceFamilies: recordedFamilies(traceIndex, t.target_host_id),
      name: t.target_name,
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
      relayHostId: t.relay_host_id,
      status: t.status,
      live: t.live,
      health: t.health,
    });
    return regionTargetClusters.map((cluster) => {
      const rep = toPoint(cluster.best);
      rep.hasChinaISP = cluster.mapEntries.some(isChinaPoint);
      if (cluster.mapEntries.length >= 2) {
        rep.clusterTargets = cluster.mapEntries.map(toPoint);
      }
      return rep;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [regionTargetClusters, isChinaPoint, metricStat, traceIndex]);

  const selectObservationLine = useCallback((line: any) => {
    setGeoChinaKey('');
    // 从告警定位到隐藏的四网目标时，同时显示该目标和详情。
    if (isChinaPoint(line)) setShowChinaPoints(true);
    setGeoInspect(inspectGeoLine(line));
    setTraceSelection(prev => prev?.sourceHostId === srcHostId && prev.targetHostId === line.target_host_id ? prev : null);
    setLockSourceNonce(n => n + 1);
    setGeoFocusRegion('GLOBAL');
  }, [isChinaPoint, srcHostId]);

  const handleSelectGeoTargetRow = useCallback((line: any) => {
    // 告警和节点明细定位的是一条指定线路，优先于之前手动选择的路由地址族。
    selectObservationLine(line);
    setTraceSelection(null);
  }, [selectObservationLine]);

  const handleSelectGeoCityRow = useCallback((c: any) => {
    const match = sortedTargets.find(
      (t: any) => (c.iata && t.iata === c.iata) || (c.city && t.city === c.city)
    );
    if (match) {
      handleSelectGeoTargetRow(match);
    }
  }, [sortedTargets, handleSelectGeoTargetRow]);

  // 当前观测源全部目标按城市（IATA）归类，供链路详情随时切换目标地区与节点（同步聚合实时健康态，严重异常置顶）
  const allGeoCityEntries = useMemo(() => {
    const map = new Map<
      string,
      {
        key: string;
        label: string;
        iata: string;
        bestLine: any;
        worstLine: any;
        worstState: LinkHealthState;
        alertCount: number;
        nodeKeys: Set<string>;
      }
    >();
    const order: string[] = [];
    for (const t of sortedTargets) {
      const code = String(t.iata || '').trim().toUpperCase();
      const key = code ? `iata:${code}` : 'other';
      const st = effectiveAlertState(t?.health);
      let bucket = map.get(key);
      if (!bucket) {
        bucket = {
          key,
          label: code || '其他',
          iata: code,
          bestLine: t,
          worstLine: t,
          worstState: st,
          alertCount: isSevereState(st) ? 1 : 0,
          nodeKeys: new Set<string>(),
        };
        map.set(key, bucket);
        order.push(key);
      } else {
        if (isSevereState(st)) bucket.alertCount += 1;
        if (compareHealthState(st, bucket.worstState) > 0) {
          bucket.worstState = st;
          bucket.worstLine = t;
        }
      }
      bucket.nodeKeys.add(targetNodeKey(t));
    }
    const items = order.map((k, idx) => {
      const b = map.get(k)!;
      return {
        key: b.key,
        label: b.label,
        iata: b.iata,
        bestLine: b.bestLine,
        worstLine: b.worstLine,
        worstState: b.worstState,
        alertCount: b.alertCount,
        nodeCount: b.nodeKeys.size || 1,
        origIdx: idx,
      };
    });
    // 若存在异常地区，将其优雅置顶（严重异常 > 延迟升高 > 原延迟序），便于一眼识别异常地区
    items.sort((a, b) => {
      const tier = (s: LinkHealthState) => (isSevereState(s) ? 2 : isAlertState(s) ? 1 : 0);
      const td = tier(b.worstState) - tier(a.worstState);
      if (td !== 0) return td;
      if (tier(a.worstState) > 0) {
        const sd = compareHealthState(b.worstState, a.worstState);
        if (sd !== 0) return sd;
      }
      return a.origIdx - b.origIdx;
    });
    return items;
  }, [sortedTargets]);

  const targetChoices = useMemo(() => observationTargets(sortedTargets, srcHostId), [sortedTargets, srcHostId]);
  const geoActiveTarget = geoInspect && pickObservationLine(targetChoices, geoInspect.nodeKey, geoInspect);
  const geoActiveLines = geoInspect && targetChoices.get(geoInspect.nodeKey);
  const activeTrace = traceLinkForTarget(srcHostId, geoActiveTarget, traceSelection);
  const geoChinaLine = geoActiveTarget ? chinaTraceChoices.get(pinnedLineKey(srcHostId, geoActiveTarget)) : undefined;
  const geoChinaSelection = chinaTraceChoices.get(geoChinaKey);
  const geoChinaTrace = geoChinaLine && geoChinaSelection &&
    chinaTraceFamilies(chinaTraceChoices, geoChinaLine).get(geoChinaSelection.family) === geoChinaKey
    ? geoChinaSelection : geoChinaLine;
  const mapLine = geoActiveTarget && geoActiveLines && observedFamilyLine(
    geoActiveLines, geoActiveTarget, preferredGeoDetailView === 'trace' ? activeTrace?.family ?? geoChinaTrace?.family : undefined);
  const selectedMapTargetId = mapLine ? lineKey(mapLine) : undefined;

  const toggleChinaPoints = (visible: boolean) => {
    setShowChinaPoints(visible);
    if (!visible && geoActiveTarget && isChinaPoint(geoActiveTarget)) closeObservation();
  };

  const geoActiveFamilyOptions = useMemo(() => {
    if (!geoActiveLines || !geoActiveTarget) return [];
    const curProto = geoActiveTarget.protocol || '';
    const out: Array<{ family: 'ipv4' | 'ipv6'; line: any }> = [];
    for (const fam of ['ipv4', 'ipv6'] as const) {
      const famLines = geoActiveLines.filter((l: any) => (l.family || 'ipv4') === fam);
      if (famLines.length === 0) continue;
      const rep = famLines.find((l: any) => l.protocol === curProto) || famLines[0];
      out.push({ family: fam, line: rep });
    }
    return out;
  }, [geoActiveLines, geoActiveTarget]);

  const geoActiveProtoOptions = useMemo(() => {
    if (!geoActiveLines || !geoActiveTarget) return [];
    const curFam = geoActiveTarget.family === 'ipv6' ? 'ipv6' : 'ipv4';
    const seen = new Set<string>();
    const out: Array<{ protocol: string; line: any }> = [];
    for (const l of geoActiveLines) {
      if ((l.family || 'ipv4') !== curFam) continue;
      const p = String(l.protocol || '').toLowerCase();
      if (!p || seen.has(p)) continue;
      seen.add(p);
      out.push({ protocol: p, line: l });
    }
    return out;
  }, [geoActiveLines, geoActiveTarget]);

  const pickObservationTarget = useCallback((key: string) => {
    const line = pickObservationLine(targetChoices, key, geoInspect);
    if (line) selectObservationLine(line);
  }, [targetChoices, geoInspect, selectObservationLine]);

  const inspectMapSource = useCallback(() => {
    const target = geoActiveTarget || sortedTargets.find(t => t.target_host_id !== srcHostId);
    if (target) selectObservationLine(target);
  }, [geoActiveTarget, sortedTargets, srcHostId, selectObservationLine]);

  const selectMapTarget = useCallback((point: GeoNodePoint) => {
    // 弧线直接携带实测行键。不能再次按城市或主机取第一条，否则点击高亮弧会换栈。
    const line = sortedTargets.find(t => lineKey(t) === point.id);
    if (!line || line.target_host_id === srcHostId) return;
    if (geoActiveTarget?.target_host_id && line.target_host_id === geoActiveTarget.target_host_id &&
        preferredGeoDetailView === 'trace' && point.id === selectedMapTargetId) {
      selectObservationLine(geoActiveTarget);
    } else {
      selectObservationLine(line);
    }
  }, [sortedTargets, srcHostId, geoActiveTarget, selectedMapTargetId, preferredGeoDetailView, selectObservationLine]);

  const handleSelectGeoFamily = useCallback(
    (fam: 'ipv4' | 'ipv6') => {
      if (!geoActiveLines) return;
      const curProto = geoActiveTarget?.protocol || '';
      const famLines = geoActiveLines.filter((l: any) => (l.family || 'ipv4') === fam);
      const nextLine = famLines.find((l: any) => l.protocol === curProto) || famLines[0];
      if (!nextLine) return;
      selectObservationLine(nextLine);
    },
    [geoActiveLines, geoActiveTarget, selectObservationLine]
  );

  const handleSelectGeoProto = useCallback(
    (nextProto: string) => {
      if (!geoActiveLines || !geoActiveTarget) return;
      const curFam = geoActiveTarget.family === 'ipv6' ? 'ipv6' : 'ipv4';
      const nextLine = geoActiveLines.find(
        (l: any) => (l.family || 'ipv4') === curFam && String(l.protocol || '').toLowerCase() === nextProto
      );
      if (!nextLine) return;
      selectObservationLine(nextLine);
    },
    [geoActiveLines, geoActiveTarget, selectObservationLine]
  );

  // 全球详情、固定曲线和直方图共享每个窗口的请求与数据，避免重复拉取同一线路。
  const activeGeoLatencyPinKey = geoActiveTarget && srcHostId ? pinnedLineKey(srcHostId, geoActiveTarget) : '';
  const geoTargets = useMemo(() => {
    const targets = pinnedGeoLatency.map(p => seriesTarget(p.pinKey, p.source_host_id, p));
    if (geoActiveTarget && activeGeoLatencyPinKey) {
      targets.push(seriesTarget(activeGeoLatencyPinKey, srcHostId, geoActiveTarget));
    }
    for (const card of pinnedGeoHistograms) {
      for (const line of card.lines) {
        if (line.source_host_id) targets.push(seriesTarget(line.dataKey, line.source_host_id, line, false));
      }
    }
    return targets;
  }, [pinnedGeoLatency, pinnedGeoHistograms, geoActiveTarget, activeGeoLatencyPinKey, srcHostId]);
  const {
    samples: geoPinnedData, meta: geoPinnedMetaMap, loading: geoSeriesLoading, window: geoWindow, error: geoError,
  } = useNetworkSeries({
    scope: 'admin',
    enabled: subTab === 'global',
    targets: geoTargets,
    window: resolvedWindow,
    rangeKey,
    refreshTick,
    maintainHistory: true,
  });
  const geoSeries = geoPinnedData[activeGeoLatencyPinKey] ?? EMPTY_SAMPLES;
  const geoSeriesMeta = geoPinnedMetaMap[activeGeoLatencyPinKey];
  const liveRoundBudget = Math.max(1, Math.min(1500, Math.ceil(resolvedWindow.spanMs / 15_000)));

  const isActiveGeoLatencyPinned = useMemo(
    () => Boolean(activeGeoLatencyPinKey && pinnedGeoLatency.some((p) => p.pinKey === activeGeoLatencyPinKey)),
    [activeGeoLatencyPinKey, pinnedGeoLatency]
  );

  const togglePinGeoLatency = useCallback((candidate: PinnedGeoLatencyItem) => {
    setPinnedGeoLatency((prev) => {
      if (prev.some((x) => x.pinKey === candidate.pinKey)) {
        return prev.filter((x) => x.pinKey !== candidate.pinKey);
      }
      if (prev.length >= 8) {
        setMsg('最多同时临时固定 8 条全球延迟曲线，请先取消一条旧固定');
        return prev;
      }
      return [...prev, candidate];
    });
  }, []);

  const togglePinCurrentGeoLatency = useCallback(() => {
    if (!geoActiveTarget || !srcHostId) return;
    const pk = pinnedLineKey(srcHostId, geoActiveTarget);
    const relayName = geoActiveTarget.relay_host_id ? hostNameMap.get(geoActiveTarget.relay_host_id) || '' : '';
    const dstIATA =
      (geoActiveTarget.iata ? String(geoActiveTarget.iata).toUpperCase() : '') ||
      (geoActiveTarget.target_host_id ? hostIATAMap.get(geoActiveTarget.target_host_id) : '') ||
      '';
    togglePinGeoLatency({
      pinKey: pk,
      source_host_id: srcHostId,
      source_host_name: currentSourceName,
      source_iata: hostIATAMap.get(srcHostId),
      target_id: geoActiveTarget.target_id,
      target_name: cleanTargetName(geoActiveTarget.target_name),
      target_host_id: geoActiveTarget.target_host_id,
      target_iata: dstIATA || undefined,
      protocol: geoActiveTarget.protocol || 'tcp',
      family: geoActiveTarget.family || 'ipv4',
      route_mode: geoActiveTarget.route_mode || 'direct',
      relay_host_id: geoActiveTarget.relay_host_id,
      relay_host_name: relayName || undefined,
    });
  }, [geoActiveTarget, srcHostId, currentSourceName, hostNameMap, hostIATAMap, togglePinGeoLatency]);

  const togglePinGeoBandwidth = useCallback((candidate: PinnedGeoBandwidthItem) => {
    setPinnedGeoBandwidth((prev) => {
      if (prev.some((x) => x.pinKey === candidate.pinKey)) {
        return prev.filter((x) => x.pinKey !== candidate.pinKey);
      }
      if (prev.length >= 6) {
        setMsg('最多同时临时固定 6 张测速对比面板，请先取消一张旧固定');
        return prev;
      }
      return [...prev, candidate];
    });
  }, []);

  const updatePinnedGeoBandwidthSnapshot = useCallback((pinKey: string, snap: BandwidthPinSnapshot) => {
    setPinnedGeoBandwidth((prev) => {
      let changed = false;
      const next = prev.map((item) => {
        if (item.pinKey !== pinKey) return item;
        if (
          item.routeMode === snap.routeMode &&
          item.protocol === snap.protocol &&
          item.durationSec === snap.durationSec &&
          item.targetMbps === snap.targetMbps &&
          item.result === snap.result
        ) {
          return item;
        }
        changed = true;
        return {
          ...item,
          routeMode: snap.routeMode,
          protocol: snap.protocol,
          durationSec: snap.durationSec,
          targetMbps: snap.targetMbps,
          result: snap.result,
        };
      });
      return changed ? next : prev;
    });
  }, []);

  // 汇总所选线路当前时间段内的延迟与丢包统计（优先由原始序列精确计算）
  const geoSummary = useMemo(() => {
    if (!geoActiveTarget) return null;
    const list = geoSeries || [];
    const valid = list.filter(
      (s: any) => s.status_code !== 'icmp_unavailable' && s.loss_pct < 100 && (s.mean_ms > 0 || s.p95_ms > 0)
    );
    const nonUnavail = list.filter((s: any) => s.status_code !== 'icmp_unavailable');
    let totalSent = 0;
    let totalOk = 0;
    let totalLossSum = 0;
    for (const s of nonUnavail) {
      totalSent += Number(s.sent_count || 0);
      totalOk += Number(s.success_count || 0);
      totalLossSum += Number(s.loss_pct || 0);
    }
    const lossPct =
      totalSent > 0
        ? Math.max(0, Math.min(100, ((totalSent - totalOk) * 100) / totalSent))
        : nonUnavail.length > 0
          ? totalLossSum / nonUnavail.length
          : Number(geoActiveTarget.loss_pct || 0);

    const allRawRTTs: number[] = [];
    for (const s of valid) {
      if (Array.isArray(s.raw_samples_ms) && s.raw_samples_ms.length > 0) {
        for (const v of s.raw_samples_ms) {
          if (typeof v === 'number' && Number.isFinite(v) && v >= 0) allRawRTTs.push(v);
        }
      } else {
        const pv = pickSampleP50(s);
        if (pv > 0) allRawRTTs.push(pv);
      }
    }
    allRawRTTs.sort((a, b) => a - b);
    const p50Ms =
      allRawRTTs.length > 0
        ? allRawRTTs[Math.min(allRawRTTs.length - 1, Math.max(0, Math.ceil(allRawRTTs.length * 0.5) - 1))]
        : Number((geoActiveTarget.p50_ms > 0 ? geoActiveTarget.p50_ms : geoActiveTarget.mean_ms) || 0);
    const minMs =
      valid.length > 0
        ? Math.min(...valid.map((s: any) => Number(s.min_ms > 0 ? s.min_ms : pickSampleP50(s))))
        : 0;
    const maxMs =
      valid.length > 0
        ? Math.max(...valid.map((s: any) => Number(s.max_ms > 0 ? s.max_ms : s.p95_ms || pickSampleP50(s))))
        : Number(geoActiveTarget.max_ms || 0);
    const p95Ms =
      allRawRTTs.length > 0
        ? allRawRTTs[Math.min(allRawRTTs.length - 1, Math.max(0, Math.ceil(allRawRTTs.length * 0.95) - 1))]
        : Number(geoActiveTarget.p95_ms || 0);
    const stdMs =
      valid.length > 0
        ? valid.reduce((acc: number, s: any) => acc + Number(s.stddev_ms || 0), 0) / valid.length
        : 0;

    const tcpVals = valid.filter((s: any) => Number(s.tcp_connect_ms) > 0).map((s: any) => Number(s.tcp_connect_ms));
    const tlsVals = valid.filter((s: any) => Number(s.tls_handshake_ms) > 0).map((s: any) => Number(s.tls_handshake_ms));
    const avgTcpMs = tcpVals.length > 0 ? tcpVals.reduce((a: number, b: number) => a + b, 0) / tcpVals.length : 0;
    const avgTlsMs = tlsVals.length > 0 ? tlsVals.reduce((a: number, b: number) => a + b, 0) / tlsVals.length : 0;

    return {
      sampleCount: list.length,
      validCount: valid.length,
      totalSent,
      totalOk,
      lossPct,
      availPct: Math.max(0, 100 - lossPct),
      p50Ms,
      minMs,
      p95Ms,
      maxMs,
      stdMs,
      avgTcpMs,
      avgTlsMs,
      unavail: geoActiveTarget.status === 'icmp_unavailable' && valid.length === 0,
    };
  }, [geoActiveTarget, geoSeries]);

  const geoSmokePingLines: SmokePingLineItem[] = useMemo(() => {
    if (!geoActiveTarget) return [];
    const tm = resolveTraceMetaForLine(geoActiveTarget);
    const relayName = geoActiveTarget.relay_host_id ? hostNameMap.get(geoActiveTarget.relay_host_id) || '' : '';
    const dstIATA =
      (geoActiveTarget.iata ? String(geoActiveTarget.iata).toUpperCase() : '') ||
      (geoActiveTarget.target_host_id ? hostIATAMap.get(geoActiveTarget.target_host_id) : '') ||
      '';
    return [
      {
        key: activeGeoLatencyPinKey || lineKey(geoActiveTarget),
        label: formatLineLabel(geoActiveTarget),
        sourceHostId: srcHostId,
        sourceHostName: currentSourceName,
        sourceIATA: hostIATAMap.get(srcHostId),
        targetName: cleanTargetName(geoActiveTarget.target_name),
        targetIATA: dstIATA || undefined,
        protocol: geoActiveTarget.protocol || 'tcp',
        family: geoActiveTarget.family || 'ipv4',
        routeMode: geoActiveTarget.route_mode || 'direct',
        relayHostName: relayName,
        routePath: tm?.routePath,
        routeLabel: tm?.routeLabel,
        routeTier: tm?.routeTier,
        routeDetail: tm?.routeDetail,
        incidents: geoActiveTarget.health?.suppressed ? undefined : geoSeriesMeta?.incidents,
        suppressAlertVisual: Boolean(geoActiveTarget.health?.suppressed),
        baselineP50Ms:
          geoSeriesMeta?.baselineP50Ms ??
          (geoActiveTarget.health?.baseline_p50_ms > 0 ? geoActiveTarget.health.baseline_p50_ms : undefined),
        baselineMadMs:
          geoSeriesMeta?.baselineMadMs ??
          (typeof geoActiveTarget.health?.baseline_mad_ms === 'number' &&
          geoActiveTarget.health.baseline_mad_ms >= 0
            ? geoActiveTarget.health.baseline_mad_ms
            : undefined),
        onOpenRouteTrace: tm?.onOpenRouteTrace,
        pinned: isActiveGeoLatencyPinned,
        onTogglePin: togglePinCurrentGeoLatency,
        liveRoundBudget,
        samples: geoSeries,
      },
    ];
  }, [
    geoActiveTarget,
    geoSeries,
    geoSeriesMeta,
    formatLineLabel,
    resolveTraceMetaForLine,
    hostNameMap,
    hostIATAMap,
    srcHostId,
    currentSourceName,
    activeGeoLatencyPinKey,
    isActiveGeoLatencyPinned,
    togglePinCurrentGeoLatency,
    liveRoundBudget,
  ]);

  // 全球网络固定延迟对比清单（全部已固定面板 + 可选并入当前正在查看的不同线路，自动计算跨源色标与区分信息）
  const geoPinnedCompareItems: SmokePingLineItem[] = useMemo(() => {
    if (pinnedGeoLatency.length === 0) return [];
    const list: SmokePingLineItem[] = [];
    const seen = new Set<string>();
    for (const p of pinnedGeoLatency) {
      seen.add(p.pinKey);
      const samples = geoPinnedData[p.pinKey] ?? EMPTY_SAMPLES;
      const pMeta = geoPinnedMetaMap[p.pinKey];
      list.push({
        key: p.pinKey,
        label: formatChartLineTitle(p.source_host_name, p.target_name),
        sourceHostId: p.source_host_id,
        sourceHostName: p.source_host_name,
        sourceIATA: p.source_iata || hostIATAMap.get(p.source_host_id),
        targetName: cleanTargetName(p.target_name),
        targetIATA: p.target_iata || (p.target_host_id ? hostIATAMap.get(p.target_host_id) : undefined),
        protocol: p.protocol || 'tcp',
        family: p.family || 'ipv4',
        routeMode: p.route_mode || 'direct',
        relayHostName: p.relay_host_name,
        incidents: pMeta?.incidents,
        baselineP50Ms: pMeta?.baselineP50Ms,
        baselineMadMs: pMeta?.baselineMadMs,
        pinned: true,
        onTogglePin: () => togglePinGeoLatency(p),
        onRemove: () => togglePinGeoLatency(p),
        liveRoundBudget,
        samples,
      });
    }
    if (
      geoPinIncludeActive &&
      geoInspect &&
      geoActiveTarget &&
      srcHostId &&
      activeGeoLatencyPinKey &&
      !seen.has(activeGeoLatencyPinKey)
    ) {
      const relayName = geoActiveTarget.relay_host_id ? hostNameMap.get(geoActiveTarget.relay_host_id) || '' : '';
      const dstIATA =
        (geoActiveTarget.iata ? String(geoActiveTarget.iata).toUpperCase() : '') ||
        (geoActiveTarget.target_host_id ? hostIATAMap.get(geoActiveTarget.target_host_id) : '') ||
        '';
      list.push({
        key: activeGeoLatencyPinKey,
        label: formatChartLineTitle(currentSourceName, geoActiveTarget.target_name),
        sourceHostId: srcHostId,
        sourceHostName: currentSourceName,
        sourceIATA: hostIATAMap.get(srcHostId),
        targetName: cleanTargetName(geoActiveTarget.target_name),
        targetIATA: dstIATA || undefined,
        protocol: geoActiveTarget.protocol || 'tcp',
        family: geoActiveTarget.family || 'ipv4',
        routeMode: geoActiveTarget.route_mode || 'direct',
        relayHostName: relayName || undefined,
        incidents: geoActiveTarget.health?.suppressed ? undefined : geoSeriesMeta?.incidents,
        suppressAlertVisual: Boolean(geoActiveTarget.health?.suppressed),
        baselineP50Ms:
          geoSeriesMeta?.baselineP50Ms ??
          (geoActiveTarget.health?.baseline_p50_ms > 0 ? geoActiveTarget.health.baseline_p50_ms : undefined),
        baselineMadMs:
          geoSeriesMeta?.baselineMadMs ??
          (typeof geoActiveTarget.health?.baseline_mad_ms === 'number' &&
          geoActiveTarget.health.baseline_mad_ms >= 0
            ? geoActiveTarget.health.baseline_mad_ms
            : undefined),
        pinned: false,
        onTogglePin: togglePinCurrentGeoLatency,
        liveRoundBudget,
        samples: geoSeries,
      });
    }

    const crossMeta = buildCrossSourceMeta(list.map((x) => x.sourceHostId));
    return list.map((item) => ({
      ...item,
      crossSourceMode: crossMeta.isCrossSource || list.length > 1,
      sourceAccentColor: item.sourceHostId ? crossMeta.colorBySourceId.get(item.sourceHostId) : undefined,
    }));
  }, [
    pinnedGeoLatency,
    geoPinnedData,
    geoPinnedMetaMap,
    geoPinIncludeActive,
    geoInspect,
    geoActiveTarget,
    srcHostId,
    activeGeoLatencyPinKey,
    geoSeries,
    geoSeriesMeta,
    currentSourceName,
    hostNameMap,
    hostIATAMap,
    togglePinGeoLatency,
    togglePinCurrentGeoLatency,
    liveRoundBudget,
  ]);

  const geoLatencyCrossSource = useMemo(
    () => buildCrossSourceMeta(geoPinnedCompareItems.map((x) => x.sourceHostId)),
    [geoPinnedCompareItems]
  );

  // 全球网络：当前查看链路的直方图序列（全协议兼容，包含 Agent TLS / TCP / ICMP）
  const geoHistogramLines: SmokePingLineItem[] = useMemo(() => {
    if (!geoActiveTarget) return [];
    const relayName = geoActiveTarget.relay_host_id ? hostNameMap.get(geoActiveTarget.relay_host_id) || '' : '';
    const dstIATA =
      (geoActiveTarget.iata ? String(geoActiveTarget.iata).toUpperCase() : '') ||
      (geoActiveTarget.target_host_id ? hostIATAMap.get(geoActiveTarget.target_host_id) : '') ||
      '';
    return [
      {
        key: activeGeoLatencyPinKey || lineKey(geoActiveTarget),
        label: formatLineLabel(geoActiveTarget),
        sourceHostId: srcHostId,
        sourceHostName: currentSourceName,
        sourceIATA: hostIATAMap.get(srcHostId),
        targetName: cleanTargetName(geoActiveTarget.target_name),
        targetIATA: dstIATA || undefined,
        protocol: geoActiveTarget.protocol || 'tcp',
        family: geoActiveTarget.family || 'ipv4',
        routeMode: geoActiveTarget.route_mode || 'direct',
        relayHostName: relayName || undefined,
        pinned: isActiveGeoLatencyPinned,
        onTogglePin: togglePinCurrentGeoLatency,
        liveRoundBudget,
        samples: geoSeries,
      },
    ];
  }, [
    geoActiveTarget,
    geoSeries,
    formatLineLabel,
    hostNameMap,
    hostIATAMap,
    srcHostId,
    currentSourceName,
    activeGeoLatencyPinKey,
    isActiveGeoLatencyPinned,
    togglePinCurrentGeoLatency,
    liveRoundBudget,
  ]);

  const activeGeoHistRef: PinnedHistogramLineRef | null = useMemo(() => {
    if (!geoActiveTarget || !srcHostId || !activeGeoLatencyPinKey) return null;
    const relayName = geoActiveTarget.relay_host_id ? hostNameMap.get(geoActiveTarget.relay_host_id) || '' : '';
    const dstIATA =
      (geoActiveTarget.iata ? String(geoActiveTarget.iata).toUpperCase() : '') ||
      (geoActiveTarget.target_host_id ? hostIATAMap.get(geoActiveTarget.target_host_id) : '') ||
      '';
    return {
      dataKey: activeGeoLatencyPinKey,
      source_host_id: srcHostId,
      source_host_name: currentSourceName,
      source_iata: hostIATAMap.get(srcHostId),
      target_id: geoActiveTarget.target_id,
      target_name: cleanTargetName(geoActiveTarget.target_name),
      target_host_id: geoActiveTarget.target_host_id,
      target_iata: dstIATA || undefined,
      protocol: geoActiveTarget.protocol || 'tcp',
      family: geoActiveTarget.family || 'ipv4',
      route_mode: geoActiveTarget.route_mode || 'direct',
      relay_host_id: geoActiveTarget.relay_host_id,
      relay_host_name: relayName || undefined,
    };
  }, [geoActiveTarget, srcHostId, activeGeoLatencyPinKey, currentSourceName, hostNameMap, hostIATAMap]);

  const activeGeoHistPinKey = useMemo(
    () => (activeGeoHistRef ? buildHistogramPinKey([activeGeoHistRef.dataKey]) : ''),
    [activeGeoHistRef]
  );

  const isActiveGeoHistPinned = useMemo(
    () => Boolean(activeGeoHistPinKey && pinnedGeoHistograms.some((c) => c.pinKey === activeGeoHistPinKey)),
    [activeGeoHistPinKey, pinnedGeoHistograms]
  );

  const geoPinnedCompareHistRefs: PinnedHistogramLineRef[] = useMemo(() => {
    const out: PinnedHistogramLineRef[] = [];
    const seen = new Set<string>();
    for (const p of pinnedGeoLatency) {
      if (seen.has(p.pinKey)) continue;
      seen.add(p.pinKey);
      out.push({
        dataKey: p.pinKey,
        source_host_id: p.source_host_id,
        source_host_name: p.source_host_name,
        source_iata: p.source_iata || hostIATAMap.get(p.source_host_id),
        target_id: p.target_id,
        target_name: cleanTargetName(p.target_name),
        target_host_id: p.target_host_id,
        target_iata: p.target_iata || (p.target_host_id ? hostIATAMap.get(p.target_host_id) : undefined),
        protocol: p.protocol || 'tcp',
        family: p.family || 'ipv4',
        route_mode: p.route_mode || 'direct',
        relay_host_id: p.relay_host_id,
        relay_host_name: p.relay_host_name,
      });
    }
    if (geoPinIncludeActive && activeGeoHistRef && !seen.has(activeGeoHistRef.dataKey)) {
      out.push(activeGeoHistRef);
    }
    return out;
  }, [pinnedGeoLatency, geoPinIncludeActive, activeGeoHistRef, hostIATAMap]);

  const geoPinnedCompareHistPinKey = useMemo(
    () => buildHistogramPinKey(geoPinnedCompareHistRefs.map((r) => r.dataKey)),
    [geoPinnedCompareHistRefs]
  );

  const isGeoPinnedCompareHistPinned = useMemo(
    () => Boolean(geoPinnedCompareHistPinKey && pinnedGeoHistograms.some((c) => c.pinKey === geoPinnedCompareHistPinKey)),
    [geoPinnedCompareHistPinKey, pinnedGeoHistograms]
  );

  const togglePinGeoHistogramCard = useCallback((refs: PinnedHistogramLineRef[], snap: HistogramPinSnapshot) => {
    const pk = buildHistogramPinKey(refs.map((r) => r.dataKey));
    if (!pk || refs.length === 0) return;
    setPinnedGeoHistograms((prev) => {
      if (prev.some((c) => c.pinKey === pk)) {
        return prev.filter((c) => c.pinKey !== pk);
      }
      if (prev.length >= 6) {
        setMsg('最多同时固定 6 张全球网络直方图，请先取消一张旧固定');
        return prev;
      }
      const title = formatHistogramPinTitle(
        refs.map((r) => ({
          sourceHostId: r.source_host_id,
          sourceHostName: r.source_host_name,
          targetName: r.target_name,
        })),
        '全球网络延迟分布直方图'
      );
      return [
        ...prev,
        {
          pinKey: pk,
          title,
          lines: refs,
          bucketMode: snap.bucketMode,
          tailMode: snap.tailMode,
          manualClipRange: snap.manualClipRange ?? null,
          pinnedAt: Date.now(),
        },
      ];
    });
  }, []);

  const handleTogglePinCurrentGeoHistogram = useCallback(
    (snap: HistogramPinSnapshot) => {
      if (!activeGeoHistRef) return;
      togglePinGeoHistogramCard([activeGeoHistRef], snap);
    },
    [activeGeoHistRef, togglePinGeoHistogramCard]
  );

  const handleTogglePinGeoCompareHistogram = useCallback(
    (snap: HistogramPinSnapshot) => {
      if (geoPinnedCompareHistRefs.length === 0) return;
      togglePinGeoHistogramCard(geoPinnedCompareHistRefs, snap);
    },
    [geoPinnedCompareHistRefs, togglePinGeoHistogramCard]
  );

  const handleUnpinGeoHistogram = useCallback((pinKey: string) => {
    setPinnedGeoHistograms((prev) => prev.filter((c) => c.pinKey !== pinKey));
  }, []);

  const handleUpdateGeoHistogramSettings = useCallback((pinKey: string, snap: HistogramPinSnapshot) => {
    setPinnedGeoHistograms((prev) =>
      prev.map((c) =>
        c.pinKey === pinKey
          ? {
              ...c,
              bucketMode: snap.bucketMode,
              tailMode: snap.tailMode,
              manualClipRange: snap.manualClipRange ?? null,
            }
          : c
      )
    );
  }, []);

  const getGeoHistogramSamples = useCallback(
    (line: PinnedHistogramLineRef) => geoPinnedData[line.dataKey] ?? EMPTY_SAMPLES,
    [geoPinnedData]
  );

  // 清理失效的全球叠图隐藏键
  useEffect(() => {
    const valid = new Set(geoPinnedCompareItems.map((l) => l.key));
    setGeoOverlayHiddenKeys((prev) => {
      let changed = false;
      const next = new Set<string>();
      for (const k of prev) {
        if (valid.has(k)) next.add(k);
        else changed = true;
      }
      return changed ? next : prev;
    });
  }, [geoPinnedCompareItems]);

  const toggleGeoOverlayLegendKey = useCallback((key: string) => {
    setGeoOverlayHiddenKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }, []);

  const handleTimeRangeSelect = useCallback((f: number, t: number) => {
    setTimeRange(timeRangeFromMs(f, t));
  }, []);

  const chinaCrossSource = useMemo(
    () => buildCrossSourceMeta(selectedLineItems.map((l) => l.sourceHostId)),
    [selectedLineItems]
  );

  const overlaySourceCount = chinaCrossSource.sourceCount;

  // 当前全球网络正在查看的带宽测速链路 pinKey（用于同步当前卡片图钉状态与避免重复展示）
  const activeGeoBwContext = useMemo(() => {
    if (!geoInspect || !geoActiveTarget || !geoActiveTarget.target_host_id || geoActiveTarget.target_host_id === srcHostId) {
      return null;
    }
    const sObj = hosts.find((h: any) => h.id === srcHostId);
    const dObj = hosts.find((h: any) => h.id === geoActiveTarget.target_host_id);
    const matchedRule = findRelayRuleForPair(relayRules, srcHostId, geoActiveTarget.target_host_id);
    const relayObj = matchedRule ? hosts.find((h: any) => h.id === matchedRule.relay_host_id) : null;
    const segPol = matchedRule
      ? getRuleSegmentPoliciesForPair(matchedRule, srcHostId, geoActiveTarget.target_host_id)
      : { segA: 'auto' as const, segB: 'auto' as const };
    const directFamily: 'ipv4' | 'ipv6' = geoActiveTarget.family === 'ipv6' ? 'ipv6' : 'ipv4';
    const pinKey = geoBwPinKey(
      srcHostId,
      geoActiveTarget.target_host_id,
      directFamily,
      activeGeoBwSnap.routeMode,
      activeGeoBwSnap.protocol
    );
    return {
      pinKey,
      sourceHostId: srcHostId,
      sourceHostName: sObj?.name || overview?.source_host_name || srcHostId,
      sourceIATA: hostIATAMap.get(srcHostId),
      sourceInboundEnabled: Boolean(sObj?.inbound?.enabled),
      targetHostId: geoActiveTarget.target_host_id,
      targetHostName: dObj?.name || geoActiveTarget.target_name,
      targetIATA: hostIATAMap.get(geoActiveTarget.target_host_id) || (geoActiveTarget.iata ? String(geoActiveTarget.iata).toUpperCase() : undefined),
      targetInboundEnabled: Boolean(dObj?.inbound?.enabled),
      directFamily,
      relayHostId: matchedRule?.relay_host_id,
      relayHostName: matchedRule?.relay_name || relayObj?.name,
      relayIATA: matchedRule?.relay_iata || relayObj?.iata,
      segmentAFamily: segPol.segA,
      segmentBFamily: segPol.segB,
    };
  }, [geoInspect, geoActiveTarget, srcHostId, hosts, relayRules, overview?.source_host_name, hostIATAMap, activeGeoBwSnap.routeMode, activeGeoBwSnap.protocol]);

  const isActiveGeoBwPinned = useMemo(
    () => Boolean(activeGeoBwContext && pinnedGeoBandwidth.some((p) => p.pinKey === activeGeoBwContext.pinKey)),
    [activeGeoBwContext, pinnedGeoBandwidth]
  );

  const handleTogglePinCurrentGeoBw = useCallback(
    (snap: BandwidthPinSnapshot) => {
      if (!activeGeoBwContext) return;
      const pk = geoBwPinKey(
        activeGeoBwContext.sourceHostId,
        activeGeoBwContext.targetHostId,
        activeGeoBwContext.directFamily,
        snap.routeMode,
        snap.protocol
      );
      togglePinGeoBandwidth({
        pinKey: pk,
        sourceHostId: activeGeoBwContext.sourceHostId,
        sourceHostName: activeGeoBwContext.sourceHostName,
        sourceIATA: activeGeoBwContext.sourceIATA,
        sourceInboundEnabled: activeGeoBwContext.sourceInboundEnabled,
        targetHostId: activeGeoBwContext.targetHostId,
        targetHostName: activeGeoBwContext.targetHostName,
        targetIATA: activeGeoBwContext.targetIATA,
        targetInboundEnabled: activeGeoBwContext.targetInboundEnabled,
        directFamily: activeGeoBwContext.directFamily,
        relayHostId: activeGeoBwContext.relayHostId,
        relayHostName: activeGeoBwContext.relayHostName,
        relayIATA: activeGeoBwContext.relayIATA,
        segmentAFamily: activeGeoBwContext.segmentAFamily,
        segmentBFamily: activeGeoBwContext.segmentBFamily,
        routeMode: snap.routeMode,
        protocol: snap.protocol,
        durationSec: snap.durationSec,
        targetMbps: snap.targetMbps,
        result: snap.result,
      });
    },
    [activeGeoBwContext, togglePinGeoBandwidth]
  );

  const bwRouteKey = activeGeoBwContext && JSON.stringify([
    activeGeoBwContext.sourceHostId, activeGeoBwContext.targetHostId,
    activeGeoBwContext.directFamily, activeGeoBwContext.relayHostId,
  ]);
  const lastBwRoute = useRef<string | null>(null);
  const bwInitial = lastBwRoute.current === bwRouteKey ? activeGeoBwSnap : undefined;
  const handleActiveGeoBwSnapshotChange = useCallback(
    (snap: BandwidthPinSnapshot) => {
      lastBwRoute.current = bwRouteKey;
      setActiveGeoBwSnap(snap);
      if (!activeGeoBwContext) return;
      const pk = geoBwPinKey(
        activeGeoBwContext.sourceHostId,
        activeGeoBwContext.targetHostId,
        activeGeoBwContext.directFamily,
        snap.routeMode,
        snap.protocol
      );
      updatePinnedGeoBandwidthSnapshot(pk, snap);
    },
    [activeGeoBwContext, bwRouteKey, updatePinnedGeoBandwidthSnapshot]
  );

  const geoBwCrossSource = useMemo(() => {
    const ids = pinnedGeoBandwidth.map((p) => p.sourceHostId);
    if (activeGeoBwContext) ids.push(activeGeoBwContext.sourceHostId);
    return buildCrossSourceMeta(ids);
  }, [pinnedGeoBandwidth, activeGeoBwContext]);

  const srcHostObj = hosts.find((h) => h.id === srcHostId);
  const rangeLabelText = formatTimeRangeButtonLabel(timeRange);
  const windowShortLabel = useMemo(
    () => formatWindowShortLabel(timeRange, resolvedWindow),
    [timeRange, resolvedWindow]
  );

  // 全球网络共因聚合分组数据与交互（聚焦定位最严重受影响节点，一键固定对比全部成员）
  const { globalHealthGroups, globalMemberMetaMap } = useMemo(() => {
    const rawGroups: HealthGroupItem[] = Array.isArray(overview?.health_groups)
      ? overview.health_groups
      : [];
    const idSet = new Set<string>();
    const metaMap: Record<string, LinkHealthGroupMemberMeta> = {};
    for (const t of rankedDirectTargets) {
      const tid = String(t?.target_id || '').trim();
      if (!tid) continue;
      idSet.add(tid);
      if (!metaMap[tid]) {
        metaMap[tid] = {
          isp: t.isp || undefined,
          iata: t.iata ? String(t.iata).toUpperCase() : undefined,
          liveP50Ms: t.live?.p50_ms > 0 ? t.live.p50_ms : undefined,
          baselineP50Ms: t.health?.baseline_p50_ms > 0 ? t.health.baseline_p50_ms : undefined,
        };
      }
    }
    const groups = rawGroups.filter((g) => {
      if (!g) return false;
      return Array.isArray(g.members) && g.members.some((id) => idSet.has(id));
    });
    return { globalHealthGroups: groups, globalMemberMetaMap: metaMap };
  }, [overview?.health_groups, rankedDirectTargets]);

  const selectedGlobalMemberIds = useMemo(() => {
    const s = new Set<string>();
    for (const p of pinnedGeoLatency) {
      if (p.source_host_id === srcHostId && p.target_id) s.add(p.target_id);
    }
    return s;
  }, [pinnedGeoLatency, srcHostId]);

  const handleFocusGlobalHealthGroup = useCallback(
    (group: HealthGroupItem) => {
      const memberSet = new Set(group.members || []);
      const matched = rankedDirectTargets.filter((t: any) => memberSet.has(String(t?.target_id || '')));
      if (matched.length === 0) return;
      matched.sort((a: any, b: any) =>
        compareHealthState(b?.health?.state, a?.health?.state)
      );
      handleSelectGeoTargetRow(matched[0]);
    },
    [rankedDirectTargets, handleSelectGeoTargetRow]
  );

  const handleCompareGlobalHealthGroup = useCallback(
    (members: string[], group: HealthGroupItem) => {
      if (!srcHostId || !members || members.length === 0) return;
      const memberSet = new Set(members);
      const wantFam = group.family ? String(group.family).toLowerCase() : '';
      const wantProto = group.protocol ? String(group.protocol).toLowerCase() : '';
      const matched = rankedDirectTargets.filter((t: any) => {
        if (!memberSet.has(String(t?.target_id || ''))) return false;
        if (wantFam && String(t?.family || 'ipv4').toLowerCase() !== wantFam) return false;
        if (wantProto && String(t?.protocol || '').toLowerCase() !== wantProto) return false;
        return true;
      });
      const list =
        matched.length > 0
          ? matched
          : rankedDirectTargets.filter((t: any) => memberSet.has(String(t?.target_id || '')));
      if (list.length === 0) return;
      const srcName = srcHostObj?.name || overview?.source_host_name || srcHostId;
      const srcIata = hostIATAMap.get(srcHostId);
      setPinnedGeoLatency((prev) => {
        const next = prev.slice();
        const existing = new Set(next.map((x) => x.pinKey));
        for (const t of list) {
          const pk = pinnedLineKey(srcHostId, t);
          if (existing.has(pk)) continue;
          if (next.length >= 8) break;
          existing.add(pk);
          next.push({
            pinKey: pk,
            source_host_id: srcHostId,
            source_host_name: srcName,
            source_iata: srcIata,
            target_id: t.target_id,
            target_name: cleanTargetName(t.target_name),
            target_host_id: t.target_host_id,
            target_iata:
              (t.iata ? String(t.iata).toUpperCase() : undefined) ||
              (t.target_host_id ? hostIATAMap.get(t.target_host_id) : undefined),
            protocol: t.protocol || 'tcp',
            family: t.family || 'ipv4',
            route_mode: t.route_mode || 'direct',
            relay_host_id: t.relay_host_id,
            relay_host_name: t.relay_host_id ? hostNameMap.get(t.relay_host_id) : undefined,
          });
        }
        return next;
      });
      handleSelectGeoTargetRow(list[0]);
    },
    [
      srcHostId,
      rankedDirectTargets,
      srcHostObj?.name,
      overview?.source_host_name,
      hostIATAMap,
      hostNameMap,
      handleSelectGeoTargetRow,
    ]
  );

  const configuredChinaIDs = useMemo<Set<string> | null>(() =>
    Array.isArray(overview?.china_return_source_ids) ? new Set(overview.china_return_source_ids) : null,
    [overview?.china_return_source_ids]);
  const netHostGroups = useMemo(() => groupNodesByContinent(netHosts, (h) => ({
    countryCode: h.country_code,
    iata: h.iata,
    region: h.region,
    name: h.name,
    lat: h.lat,
    lon: h.lon,
  })), [netHosts]);
  const groupedNetHostOptions = useMemo(() =>
    netHostGroups.flatMap((g) =>
      g.items.map((h) => ({
        value: h.id,
        label: h.name,
        sublabel: h.iata || h.region,
        group: g.label,
      }))
    ), [netHostGroups]);

  const chinaSourceGroups = useMemo(() => netHostGroups.map(group => ({
    ...group, items: group.items.filter(host => configuredChinaIDs?.has(host.id)),
  })).filter(group => group.items.length > 0), [netHostGroups, configuredChinaIDs]);
  const chinaSourceIDs = useMemo(() => chinaSourceGroups.flatMap(group =>
    group.items.map(host => host.id)), [chinaSourceGroups]);
  const chinaMarkers = useMemo<ChinaReturnSource[]>(() => netHosts.filter(h =>
    configuredChinaIDs?.has(h.id) && Number.isFinite(h.lat) && Number.isFinite(h.lon) && (h.lat !== 0 || h.lon !== 0)
  ).map(h => ({ id: h.id, name: h.name, iata: h.iata, lat: h.lat, lon: h.lon })), [netHosts, configuredChinaIDs]);

  useEffect(() => {
    if (subTab !== 'china') {
      setChinaSourceTour(false);
    } else if (!lockSourceNonce && loadedSrcHostId === srcHostId && !overviewLoading && !allChinaEntries.length && chinaSourceIDs.length && !configuredChinaIDs?.has(srcHostId)) {
      // 自动选源时优先展示已有监测；手动选中的空源要保留，便于直接添加四网目标。
      setSrcHostId(chinaSourceIDs[0]);
    }
  }, [subTab, srcHostId, chinaSourceIDs, configuredChinaIDs, loadedSrcHostId, overviewLoading, allChinaEntries.length, lockSourceNonce]);

  const tourDirectoryKey = JSON.stringify(chinaSourceIDs);
  useEffect(() => {
    skippedTourSources.current.clear();
  }, [chinaFamily, chinaProto, tourDirectoryKey]);
  const tourIsps = useMemo(() => availableChinaIsps.filter(isp => isp !== '教育网'), [availableChinaIsps]);
  const clearChinaSource = useCallback(() => {
    skippedTourSources.current.clear();
    setChinaTraceKey('');
    setSelectedLines([]);
    setChinaTrendDismissed(true);
    chinaIspStore.setHoveredCell(null);
    chinaIspStore.setGlobeHovered(false);
    chinaIspStore.advanceIsp(tourIsps[0] ?? '电信');
    chinaIspStore.setAutoCycle(true);
    setChinaTourEpoch(n => n + 1);
    setChinaSourceTour(true);
  }, [chinaIspStore, tourIsps]);

  const advanceChinaSource = useCallback(() => {
    const start = chinaSourceIDs.indexOf(srcHostId);
    for (let i = 1; i <= chinaSourceIDs.length; i++) {
      const id = chinaSourceIDs[(start + i) % chinaSourceIDs.length];
      if (skippedTourSources.current.has(id)) continue;
      chinaIspStore.advanceIsp(id === srcHostId ? (tourIsps[0] ?? '电信') : '电信');
      setSrcHostId(id);
      setChinaTourEpoch(n => n + 1);
      return;
    }
    setChinaSourceTour(false);
    chinaIspStore.setAutoCycle(false);
  }, [chinaSourceIDs, srcHostId, chinaIspStore, tourIsps]);

  useEffect(() => {
    if (!chinaSourceTour || subTab !== 'china' || showNetSkeleton || !configuredChinaIDs?.has(srcHostId)) return;
    if (tourIsps.length === 0) {
      skippedTourSources.current.add(srcHostId);
      advanceChinaSource();
    }
  }, [chinaSourceTour, subTab, showNetSkeleton, srcHostId, tourIsps, configuredChinaIDs, advanceChinaSource]);

  const groupedAgentHostOptions = useMemo(() => {
    return groupNodesByContinent(agentHosts, (h) => ({
      countryCode: h.country_code,
      iata: h.iata,
      region: h.region,
      name: h.name,
      lat: h.lat,
      lon: h.lon,
    })).flatMap((g) =>
      g.items.map((h) => ({
        value: h.id,
        label: h.name,
        sublabel: h.iata || h.region,
        group: g.label,
      }))
    );
  }, [agentHosts]);

  const mobileNetHostOptions = useMemo(
    () => groupedNetHostOptions.map((o) => ({ id: o.value, name: o.label, sublabel: o.sublabel ? `${o.group} · ${o.sublabel}` : o.group })),
    [groupedNetHostOptions]
  );
  const mobileAgentHostOptions = useMemo(
    () => groupedAgentHostOptions.map((o) => ({ id: o.value, name: o.label, sublabel: o.sublabel ? `${o.group} · ${o.sublabel}` : o.group })),
    [groupedAgentHostOptions]
  );

  const hasChinaAnalysis = chinaChartRoutes.length > 0;
  const showChinaSkeleton = !hasChinaAnalysis && showNetSkeleton && !configuredChinaIDs?.has(srcHostId);
  const showChinaEmptyState = !hasChinaAnalysis && !showNetSkeleton && (noNetHosts || allChinaEntries.length === 0);
  const hasDesktopChinaDock = subTab === 'china' && !showChinaSkeleton && !showChinaEmptyState && chinaSourceGroups.length > 0;
  const chinaTargetHint = chinaTargetCount === 0
    ? '请先在「系统设置 → 网络与路由 → 中国四网」填写探测地址和端口。'
    : chinaTargetCount === null
      ? '四网目标由管理员在「系统设置 → 网络与路由 → 中国四网」中维护。'
      : noNetHosts
        ? `已保存 ${chinaTargetCount} 个四网目标。请先为节点开启网络探测。`
        : `已保存 ${chinaTargetCount} 个四网目标${chinaSourceId ? ` · 当前观测源 ${currentSourceName}` : ''}`;
  const chinaTargetActions = chinaTargetCount !== null && (
    <>
      <GlassButton
        size="sm"
        icon={<Pencil />}
        iconPosition="start"
        material={hasChinaTemplate ? 'clear' : 'tinted'}
        className={hasChinaTemplate ? '' : 'hm-primary'}
        title="系统设置 → 网络与路由 → 中国四网"
        disabled={applyingChina}
        onClick={() => onConfigureChinaTargets(chinaSourceId)}
      >
        {hasChinaTemplate ? '编辑四网目标' : '配置四网目标'}
      </GlassButton>
      {hasChinaTemplate && chinaSourceId && (
        <GlassButton
          size="sm"
          icon={<Zap />}
          iconPosition="start"
          material={allChinaEntries.length ? 'clear' : 'tinted'}
          className={allChinaEntries.length ? '' : 'hm-primary'}
          title={`将已保存的四网目标应用至 ${currentSourceName}`}
          disabled={applyingChina || showNetSkeleton}
          onClick={applyChinaISP}
        >
          {applyingChina ? '正在应用…' : allChinaEntries.length ? '重新应用' : '添加至当前观测源'}
        </GlassButton>
      )}
    </>
  );
  const targetAddressField = newDstHost ? (
    <div className="hm-card-subtle space-y-1 p-3 text-[var(--hm-muted)]">
      <div className="break-all">节点地址 <span className="font-mono text-[var(--hm-text)]">{targetAddr || '未配置'}</span></div>
      {newProto !== 'icmp' && (
        <div>入站端口 <span className="font-mono text-[var(--hm-text)]">{targetPort || '未配置'}</span></div>
      )}
    </div>
  ) : (
    <div>
      <label htmlFor="hm-target-addr" className="block text-[var(--hm-muted)] mb-1.5 md:mb-1 font-medium">外部目标域名 / IP *</label>
      <input
        id="hm-target-addr"
        required
        autoCapitalize="none"
        autoCorrect="off"
        spellCheck={false}
        value={newAddr}
        onChange={(e) => setNewAddr(e.target.value)}
        placeholder="输入域名或 IP 地址"
        className="hm-input w-full h-11 md:h-9 px-3 font-mono"
      />
    </div>
  );
  const targetPortField = !newDstHost && (
    <div>
      <label htmlFor="hm-target-port" className="block text-[var(--hm-muted)] mb-1.5 md:mb-1 font-medium">TCP 端口 *</label>
      <input
        id="hm-target-port"
        required
        inputMode="numeric"
        value={newPort}
        onChange={(e) => setNewPort(e.target.value)}
        placeholder="输入 1–65535 的整数"
        className="hm-input w-full h-11 md:h-9 px-3 font-mono"
      />
    </div>
  );
  const targetErrorHint = targetError && <p role="alert" className="text-xs text-hm-error break-words">{targetError}</p>;

  const renderChinaTrace = (target: ChinaTraceTarget, inGlobal = false) => {
    const families = chinaTraceFamilies(chinaTraceChoices, target);
    const familyPicker = (
      <SegmentedControl size="xs" mono aria-label="路由协议栈" value={target.family}
        options={(['ipv4', 'ipv6'] as const).filter(f => families.has(f)).map(f => ({
          value: f, label: f === 'ipv4' ? 'IPv4' : 'IPv6',
        }))}
        onChange={f => {
          const key = families.get(f);
          if (!key) return;
          if (!inGlobal) return openChinaTrace(key);
          const measured = geoActiveLines?.find(t => pinnedLineKey(srcHostId, t) === key);
          if (measured) selectObservationLine(measured);
          else setGeoChinaKey(key);
        }} />
    );
    return (
      <Suspense fallback={<LoadingPill label="正在加载路由…" />}>
        <RouteHistoryPanel kind="china" sourceHostId={target.sourceHostId} sourceName={target.sourceHostName}
          iata={target.iata} isp={target.isp} targetName={target.cityLabel + target.isp} family={target.family}
          familyPicker={familyPicker} cursor={chinaTraceCursor} onCursorChange={setChinaTraceCursor}
          onTraceUpdated={updateChinaTrace} />
      </Suspense>
    );
  };

  const geoDetailView = (preferredGeoDetailView === 'trace' && !activeTrace && !geoChinaTrace) ||
    (preferredGeoDetailView === 'bandwidth' && !activeGeoBwContext) ? 'latency' : preferredGeoDetailView;
  const traceFamilyPicker = geoDetailView === 'trace' && activeTrace && (
    <SegmentedControl<TraceLink['family']>
      size="xs" mono aria-label="双向路由协议栈" value={activeTrace.family}
      onChange={family => setTraceSelection({ ...activeTrace, family })}
      options={[
        { value: 'ipv4', label: 'IPv4', title: 'IPv4 双向路由' },
        { value: 'ipv6', label: 'IPv6', title: 'IPv6 双向路由' },
      ]}
    />
  );
  const hasGeoPins = !!(pinnedGeoLatency.length || pinnedGeoHistograms.length || pinnedGeoBandwidth.length);
  useEffect(() => {
    if (subTab !== 'global' || (globeSheet === 'pins' && !hasGeoPins)) setGlobeSheet(null);
  }, [subTab, globeSheet, hasGeoPins]);

  const compareButton = hasGeoPins && (
    <button type="button" className="hm-pill-btn inline-flex h-7 items-center gap-1 px-2 text-xs"
      aria-label="固定对比" title="固定对比" aria-haspopup="dialog" onClick={() => setGlobeSheet('pins')}>
      <Pin size={13} />固定对比
    </button>
  );
  const geoDetailPanel = subTab === 'global' && geoPanelOpen && geoInspect && geoActiveTarget && geoSummary && (
    <div className="@container/link space-y-2">
      <div className={geoDetailView === 'trace' ? 'hm-route-layout' : 'flex flex-wrap items-center justify-between gap-2'}>
        <LinkDetailTabs view={geoDetailView} chart={geoDetailChartTab} hasTrace={!!activeTrace || !!geoChinaTrace} singleDirection={!!geoChinaTrace} hasBandwidth={!!activeGeoBwContext}
          onViewChange={setGeoDetailView} onChartChange={setGeoDetailChartTab} />
        {geoDetailView === 'trace' && geoChinaTrace && renderChinaTrace(geoChinaTrace, true)}
        {geoDetailView === 'trace' && activeTrace && (
          <Suspense fallback={<LoadingPill label="正在加载双向路由…" />}>
            <RouteHistoryPanel kind="global" {...activeTrace} familyPicker={traceFamilyPicker} sourceName={currentSourceName}
              cursor={traceCursor} onCursorChange={setTraceCursor} refreshOverview={refreshNetwork}
              recorded={recordedFamilies(traceIndex, activeTrace.targetHostId).includes(activeTrace.family)}
              targetName={hostNameMap.get(activeTrace.targetHostId) || cleanTargetName(geoActiveTarget.target_name)} />
          </Suspense>
        )}
        {geoDetailView === 'latency' && (
          <GlassButton
            size="sm"
            material={isActiveGeoLatencyPinned ? 'tinted' : 'clear'}
            onClick={togglePinCurrentGeoLatency}
            aria-pressed={isActiveGeoLatencyPinned}
            icon={<Pin className={isActiveGeoLatencyPinned ? 'fill-current' : ''} />}
            iconPosition="start"
            className={
              isActiveGeoLatencyPinned
                ? '!px-3 text-xs hm-primary'
                : '!px-3 text-xs'
            }
            title={
              isActiveGeoLatencyPinned
                ? '已临时固定此延迟趋势面板（切源后保留对比）· 点击取消固定'
                : '临时固定此延迟趋势面板（切换观测源/目标/协议栈后保留，支持跨源同屏叠加对比）'
            }
          >
            {isActiveGeoLatencyPinned ? '已固定趋势' : '固定趋势'}
          </GlassButton>
        )}
        {geoDetailView !== 'trace' && hasGeoPins && <span className="hm-compare-in-panel">{compareButton}</span>}
      </div>
      {geoDetailView !== 'trace' && (
        <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
          <SegmentedControl size="xs" scrollable aria-label="观测地址族" value={geoActiveTarget.family || 'ipv4'}
            onChange={handleSelectGeoFamily}
            options={geoActiveFamilyOptions.map(({ family, line }) => {
              const state = effectiveAlertState(line.health);
              const meta = isAlertState(state) || state === 'recovering' ? healthStateMeta(state) : null;
              const reading = state === 'outage' ? '中断' : fmtLatency(pickMetric(line), line.loss_pct, line.status);
              return {
                value: family,
                'aria-label': family === 'ipv6' ? 'IPv6' : 'IPv4',
                label: <span className="inline-flex items-baseline gap-1.5">{family === 'ipv6' ? 'IPv6' : 'IPv4'}
                  <span className={`tabular-nums ${meta?.textClass ?? 'text-[var(--hm-muted)]'}`}>{reading}</span>
                  {line.loss_pct > 0 && line.status !== 'icmp_unavailable' && state !== 'outage' &&
                    <span className={lossTextClassName(line.loss_pct, line.health?.suppressed)}>{formatLossPct(line.loss_pct)}</span>}
                </span>,
                title: [meta?.label, windowShortLabel, reading].filter(Boolean).join(' · '),
              };
            })} />
          {geoActiveProtoOptions.length > 1
            ? <SegmentedControl size="xs" mono aria-label="观测协议" value={geoActiveTarget.protocol}
                onChange={handleSelectGeoProto} options={geoActiveProtoOptions.map(({ protocol, line }) => {
                  const state = effectiveAlertState(line.health);
                  const meta = healthStateMeta(state);
                  return { value: protocol, label: protocol.toUpperCase(), title: meta.label,
                    icon: isAlertState(state) && <span className={`size-1.5 rounded-full ${meta.dotClass}`} aria-label={meta.label} /> };
                })} />
            : <span className="px-1 font-mono uppercase text-[var(--hm-muted)]">{geoActiveTarget.protocol}</span>}
          {activeGeoBwContext && (
            <button type="button" title="打开当前观测源的中继设置" className="hm-pill-btn ml-auto h-7 gap-1 px-2"
              onClick={() => { setRelaySourceHostId(srcHostId); setSubTab('relay'); }}>
              <Waypoints className="size-3.5" /> 中继设置
            </button>
          )}
        </div>
      )}
      <div
        hidden={geoDetailView !== 'latency'}
        className={`hm-card-subtle p-3 space-y-3 transition-all ${
          isActiveGeoLatencyPinned ? 'border-hm-accent/45 ring-1 ring-hm-focus/20' : ''
        }`}
      >
        {(() => {
          const hasGeoV4 = geoActiveFamilyOptions.some((o) => o.family === 'ipv4');
          const hasGeoV6 = geoActiveFamilyOptions.some((o) => o.family === 'ipv6');
          const geoCurFamily: 'ipv4' | 'ipv6' = geoActiveTarget.family === 'ipv6' ? 'ipv6' : 'ipv4';
          const geoFullscreenToolbarExtra = (
            <div className="flex flex-wrap items-center gap-2">
              <SegmentedControl
                size="xs"
                mono
                value={geoCurFamily}
                onChange={(fam) => handleSelectGeoFamily(fam as 'ipv4' | 'ipv6')}
                options={[
                  {
                    value: 'ipv4',
                    label: 'IPv4',
                    disabled: !hasGeoV4,
                    title: hasGeoV4 ? '切换到 IPv4（与页面同步）' : '当前节点无 IPv4 探测目标',
                  },
                  {
                    value: 'ipv6',
                    label: 'IPv6',
                    disabled: !hasGeoV6,
                    title: hasGeoV6 ? '切换到 IPv6（与页面同步）' : '当前节点无 IPv6 探测目标',
                  },
                ]}
              />
              <TimeRangePicker
                size="xs"
                align="right"
                value={timeRange}
                onChange={setTimeRange}
                onManualRefresh={triggerManualOverviewRefresh}
              />
            </div>
          );

          if (geoDetailChartTab === 'histogram') {
            return (
              <Suspense fallback={<ChartLoadingSkeleton height={220} label="正在加载延迟直方图…" />}>
                <LatencyHistogram
                  embedded
                  lines={geoHistogramLines}
                  title={`延迟分布直方图（${rangeLabelText}）`}
                  pinned={isActiveGeoHistPinned}
                  onTogglePin={handleTogglePinCurrentGeoHistogram}
                />
              </Suspense>
            );
          }
          if (geoSeries.length === 0 && geoSeriesLoading && !geoChartFullscreen) {
            return (
              <ChartLoadingSkeleton
                height={240}
                label="正在加载链路延迟采样..."
              />
            );
          }
          if (geoSeries.length === 0 && !geoSeriesLoading && !geoChartFullscreen) {
            return (
              <div className="h-44 flex items-center justify-center text-xs text-[var(--hm-muted)]">
                当前时间范围内暂无该链路的明细采样数据
              </div>
            );
          }
          return (
            <Suspense fallback={<ChartLoadingSkeleton height={240} label="正在加载波动趋势图…" />}>
              <SmokePingChart
                lines={geoSmokePingLines}
                fromMs={geoWindow.fromMs}
                toMs={geoWindow.toMs}
                metricStat={metricStat}
                peakClip={peakClip}
                onPeakClipChange={setPeakClip}
                onTimeRangeSelect={handleTimeRangeSelect}
                fullscreenOpen={geoChartFullscreen}
                onFullscreenOpenChange={setGeoChartFullscreen}
                fullscreenToolbarExtra={geoFullscreenToolbarExtra}
                loading={geoSeriesLoading}
              />
            </Suspense>
          );
        })()}
        {/* 该时间段延迟与丢包统计摘要（严重异常时 P50 格切实时 3m P50 并保留窗口次级值） */}
        <div data-num-anim="metric" className="grid grid-cols-3 gap-2 text-xs tabular-nums">
          {(() => {
            const gSup = Boolean(geoActiveTarget?.health?.suppressed);
            const gst = effectiveAlertState(geoActiveTarget?.health);
            const gSevere = !geoSummary.unavail && isSevereState(gst);
            const gMeta = gSevere ? healthStateMeta(gst) : null;
            const gLiveP50 = geoActiveTarget?.live?.p50_ms > 0 ? Number(geoActiveTarget.live.p50_ms) : 0;
            const gRatio = geoActiveTarget?.health?.ratio > 0 ? Number(geoActiveTarget.health.ratio) : 0;
            return (
              <div className={`hm-card-subtle px-3 py-2.5 ${gSevere && gMeta ? gMeta.cardClass : ''}`}>
                <div className="text-[10px] text-[var(--hm-muted)]">
                  {gSevere ? '实时 P50 (3m)' : 'P50 中位'}
                </div>
                <div className="flex items-baseline gap-1.5 mt-0.5 flex-wrap">
                  <span
                    className="text-sm font-bold"
                    style={{
                      color: gSevere
                        ? healthStateColor(gst, isLightTheme)
                        : latencyColor(
                            geoSummary.p50Ms,
                            geoSummary.lossPct,
                            geoSummary.unavail ? 'icmp_unavailable' : '',
                            gSup
                          ),
                    }}
                  >
                    {geoSummary.unavail
                      ? 'ICMP 不可用'
                      : gSevere
                        ? gst === 'outage'
                          ? '中断'
                          : gLiveP50 > 0
                            ? fmtMs(gLiveP50)
                            : fmtLatency(geoSummary.p50Ms, geoSummary.lossPct)
                        : fmtLatency(geoSummary.p50Ms, geoSummary.lossPct)}
                  </span>
                  {gSevere && gst !== 'outage' && gRatio >= 1.25 && gMeta && (
                    <span className={`text-[10px] font-mono font-semibold ${gMeta.textClass}`}>
                      ×{gRatio.toFixed(1)}
                    </span>
                  )}
                </div>
                {gSevere && (
                  <div className="text-[10px] text-[var(--hm-muted)] font-mono truncate">
                    {windowShortLabel} {fmtLatency(geoSummary.p50Ms, geoSummary.lossPct)}
                  </div>
                )}
              </div>
            );
          })()}
          <div className="hm-card-subtle px-3 py-2.5">
            <div className="text-[10px] text-[var(--hm-muted)]">P95 延迟</div>
            <div className="text-sm font-semibold text-[var(--hm-text)] mt-0.5">
              {geoSummary.unavail ? '—' : fmtLatency(geoSummary.p95Ms, geoSummary.lossPct)}
            </div>
          </div>
          <div className="hm-card-subtle px-3 py-2.5">
            <div className="text-[10px] text-[var(--hm-muted)]">MIN / MAX</div>
            <div className="text-sm font-semibold text-[var(--hm-text)] mt-0.5">
              {geoSummary.unavail || geoSummary.validCount === 0
                ? '—'
                : `${fmtMs(geoSummary.minMs)} / ${fmtMs(geoSummary.maxMs)}`}
            </div>
          </div>
          <div className="hm-card-subtle px-3 py-2.5">
            <div className="text-[10px] text-[var(--hm-muted)]">抖动 σ</div>
            <div className="text-sm font-semibold text-[var(--hm-text)] mt-0.5">
              {geoSummary.unavail || geoSummary.validCount === 0 ? '—' : `±${fmtMs(geoSummary.stdMs, true)}`}
            </div>
          </div>
          <div className="hm-card-subtle px-3 py-2.5">
            <div className="text-[10px] text-[var(--hm-muted)]">区间 PLR</div>
            <div
              className={`text-sm font-bold mt-0.5 font-mono ${
                geoSummary.unavail
                  ? 'text-[var(--hm-muted)]'
                  : lossTextClassName(
                      geoSummary.lossPct,
                      Boolean(geoActiveTarget?.health?.suppressed)
                    )
              }`}
            >
              {geoSummary.unavail ? '不可用' : formatLossPct(geoSummary.lossPct)}
            </div>
            {!geoSummary.unavail && geoSummary.totalSent > 0 && (
              <div className="text-[10px] text-[var(--hm-muted)] font-mono">
                成功 {geoSummary.totalOk}/{geoSummary.totalSent} 包
              </div>
            )}
          </div>
          <div className="hm-card-subtle px-3 py-2.5">
            <div className="text-[10px] text-[var(--hm-muted)]">
              {geoActiveTarget.protocol === 'tls' && geoSummary.avgTlsMs > 0 ? 'TCP / TLS 握手' : '采样轮次'}
            </div>
            <div className="text-sm font-semibold text-[var(--hm-text)] mt-0.5">
              {geoActiveTarget.protocol === 'tls' && geoSummary.avgTlsMs > 0
                ? `${fmtMs(geoSummary.avgTcpMs)} / ${fmtMs(geoSummary.avgTlsMs)}`
                : `${geoSummary.sampleCount} 轮`}
            </div>
            <div className="text-[10px] text-[var(--hm-muted)]">
              可用率 {geoSummary.unavail ? '—' : `${geoSummary.availPct.toFixed(2)}%`}
            </div>
          </div>
        </div>

      </div>

      {activeGeoBwContext && (
        <div hidden={geoDetailView !== 'bandwidth'}>
          <Suspense fallback={<div className="hm-card p-6 text-center text-xs text-[var(--hm-muted)]">正在加载双向带宽测速面板…</div>}>
            <BandwidthTestCard
              compact
              initialResult={bwInitial?.result}
              initialProtocol={bwInitial?.protocol}
              initialDurationSec={bwInitial?.durationSec}
              initialRouteMode={bwInitial?.routeMode}
              initialTargetMbps={bwInitial?.targetMbps}
              sourceHostId={activeGeoBwContext.sourceHostId}
              sourceHostName={activeGeoBwContext.sourceHostName}
              sourceIATA={activeGeoBwContext.sourceIATA}
              sourceInboundEnabled={activeGeoBwContext.sourceInboundEnabled}
              targetHostId={activeGeoBwContext.targetHostId}
              targetHostName={activeGeoBwContext.targetHostName}
              targetIATA={activeGeoBwContext.targetIATA}
              targetInboundEnabled={activeGeoBwContext.targetInboundEnabled}
              directFamily={activeGeoBwContext.directFamily}
              relayHostId={activeGeoBwContext.relayHostId}
              relayHostName={activeGeoBwContext.relayHostName}
              relayIATA={activeGeoBwContext.relayIATA}
              segmentAFamily={activeGeoBwContext.segmentAFamily}
              segmentBFamily={activeGeoBwContext.segmentBFamily}
              pinned={isActiveGeoBwPinned}
              onTogglePin={handleTogglePinCurrentGeoBw}
              onSnapshotChange={handleActiveGeoBwSnapshotChange}
            />
          </Suspense>
        </div>
      )}
      {allGeoCityEntries.length > 1 && geoDetailView !== 'trace' && <details className="hm-card-subtle p-2.5 space-y-2">
        <summary className="cursor-pointer text-xs text-[var(--hm-muted)]">按地区切换 · {allGeoCityEntries.length} 个地区</summary>
        {(() => {
          const severeCityCount = allGeoCityEntries.filter((c) => isSevereState(c.worstState)).length;
          const hasAnyAlertCity =
            severeCityCount > 0 || allGeoCityEntries.some((c) => isAlertState(c.worstState));
          const worstCityState = hasAnyAlertCity
            ? pickWorstHealthState(allGeoCityEntries.map((c) => c.worstState))
            : 'unknown';
          const worstCityMeta = hasAnyAlertCity ? healthStateMeta(worstCityState) : null;
          return (
            <div className="flex items-start gap-1.5 border-t border-[var(--hm-border)] pt-2.5 text-[11px] min-w-0">
              <div className="inline-flex items-center gap-1 h-7 shrink-0">
                <span className="text-[var(--hm-muted)]">地区</span>
                {worstCityMeta && severeCityCount > 0 ? (
                  <span
                    className={`inline-flex items-center gap-0.5 px-1.5 h-[17px] rounded-full border text-[9.5px] font-mono font-semibold tabular-nums ${worstCityMeta.badgeClass}`}
                    title={`${severeCityCount} 个地区存在实时链路异常，已置顶显示`}
                  >
                    <span className={`size-1.5 rounded-full ${worstCityMeta.dotClass}`} />
                    <span>{severeCityCount}</span>
                  </span>
                ) : worstCityMeta ? (
                  <span
                    className={`size-1.5 rounded-full shrink-0 ${worstCityMeta.dotClass}`}
                    title={`部分地区存在${worstCityMeta.label}，已置顶显示`}
                  />
                ) : null}
              </div>
              <div className="flex flex-wrap items-center gap-1.5 min-w-0">
                {allGeoCityEntries.map((city) => {
                  const curIata = String(geoActiveTarget.iata || '').trim().toUpperCase();
                  const isCurCity = city.iata ? curIata === city.iata : curIata === '';
                  const cState = city.worstState;
                  const cShowDot = isAlertState(cState) || cState === 'recovering';
                  const cSevere = isSevereState(cState);
                  const cMeta = cShowDot ? healthStateMeta(cState) : null;
                  const displayLine = cSevere && city.worstLine ? city.worstLine : city.bestLine;
                  const bestVal = pickMetric(displayLine);
                  const cLiveP50 = displayLine?.live?.p50_ms > 0 ? Number(displayLine.live.p50_ms) : 0;
                  const cLiveLoss =
                    displayLine?.live?.loss_pct != null
                      ? Number(displayLine.live.loss_pct)
                      : displayLine.loss_pct;
                  const cText =
                    cState === 'outage'
                      ? '中断'
                      : cSevere && cLiveP50 > 0
                        ? fmtLatency(cLiveP50, cLiveLoss, '')
                        : fmtLatency(bestVal, displayLine.loss_pct, displayLine.status);
                  const cTitle = cMeta
                    ? `${city.label} · ${cMeta.label}${city.alertCount > 0 ? `（${city.alertCount} 条异常）` : ''}${
                        cLiveP50 > 0 ? ` · 实时(3m) ${cLiveP50.toFixed(1)}ms` : ''
                      }${
                        displayLine?.health?.baseline_p50_ms > 0
                          ? ` · 基线 ${Number(displayLine.health.baseline_p50_ms).toFixed(1)}ms`
                          : ''
                      } · ${windowShortLabel} ${fmtLatency(pickMetric(city.bestLine), city.bestLine.loss_pct, city.bestLine.status)}`
                    : undefined;
                  return (
                    <button
                      key={city.key}
                      type="button"
                      title={cTitle}
                      onClick={() => {
                        selectObservationLine(displayLine);
                      }}
                      className={`hm-pill-btn h-7 px-2.5 text-[11px] tabular-nums ${
                        isCurCity ? 'hm-pill-btn-active' : ''
                      }`}
                    >
                      {cMeta && (
                        <span
                          className={`size-1.5 rounded-full shrink-0 ${cMeta.dotClass}`}
                          aria-label={cMeta.label}
                        />
                      )}
                      <span className="font-mono font-semibold">{city.label}</span>
                      {city.nodeCount >= 2 && (
                        <span className="text-[9.5px] opacity-60 font-mono">{city.nodeCount}</span>
                      )}
                      <span
                        className="font-mono font-semibold"
                        style={{
                          color: cSevere
                            ? healthStateColor(cState, isLightTheme)
                            : latencyColor(
                                bestVal,
                                displayLine.loss_pct,
                                displayLine.status,
                                Boolean(displayLine?.health?.suppressed)
                              ),
                        }}
                      >
                        {cText}
                      </span>
                    </button>
                  );
                })}
              </div>
            </div>
          );
        })()}

      </details>}
    </div>
  );

  const globalLoadFailed = Boolean(err && (!overview || awaitingGlobal));
  const globalTopology = lockSourceNonce > 0 || geoPanelOpen ? 'source' : 'backbone';
  const openRecordedTrace = (key: string, family: TraceLink['family']) => {
    const line = pickObservationLine(targetChoices, key, geoInspect);
    if (!line || !recordedFamilies(traceIndex, line.target_host_id).includes(family)) return;
    if (geoInspect?.nodeKey !== key) selectObservationLine(line);
    setTraceSelection({ sourceHostId: srcHostId, targetHostId: line.target_host_id, family });
    setGeoDetailView('trace');
  };
  const endpoints = (
    <ObservationBar picker={geoSourcePicker} targets={targetChoices} targetKey={geoInspect?.nodeKey}
      history={traceIndex} loading={showNetSkeleton} failed={globalLoadFailed} onPick={pickObservationTarget}
      onTrace={openRecordedTrace} traceFamily={activeTrace?.family} showingTrace={geoDetailView === 'trace'} />
  );
  const missingCoords = geoActiveTarget && (!mapSource || !hasGlobeCoordinates(mapSource) || !hasGlobeCoordinates(geoActiveTarget));
  const noGlobalTargets = !showNetSkeleton && !globalLoadFailed && targetChoices.size === 0;
  const globalNotice = globalLoadFailed ? (
    <div role="alert" className="pointer-events-auto flex flex-wrap items-center justify-center gap-2">
      <span>{pendingSourceName || '观测源'} 的线路加载失败</span>
      <button className="hm-pill-btn h-7 px-3 text-hm-accent" type="button" onClick={triggerManualOverviewRefresh}>重新加载</button>
    </div>
  ) : showNetSkeleton ? null
    : noNetHosts ? '暂无开启网络探测的节点'
    : noGlobalTargets && rankedDirectTargets.length ? '此源只有四网目标，可打开「中国四网观测点」'
    : noGlobalTargets ? '当前时间范围内没有直连观测数据'
    : missingCoords ? '缺少坐标，地图无法定位此链路'
    : geoActiveTarget && !mapLine ? '当前时间范围内没有此地址族的直连采样'
    : !geoPanelOpen && globalTopology === 'source' && !mapPoints.some(hasGlobeCoordinates) ? '目标没有定位坐标，可直接从上方选择'
    : null;
  const pendingDetails = geoInspect && !geoDetailPanel && (
    <div role="status" className="px-4 py-12 text-center text-xs text-[var(--hm-muted)]">
      {showNetSkeleton ? globeLoadingLabel : globalNotice || (
        <>当前观测源没有到「{geoInspect.name}」的直连数据，请选择其他目标或调整时间范围。</>
      )}
    </div>
  );

  return (
    <div className="space-y-4 md:space-y-5">
      <NetworkHeader host={headerHost} tab={subTab} onChange={next => {
        if (next === 'global' && subTab !== next) {
          showBackbone();
          setSrcHostId(preferredSourceId);
        } else if (subTab === 'global' && next === 'china') {
          const last = lastChinaSource.current;
          if (last && netHosts.some(h => h.id === last.id)) {
            setSrcHostId(last.id);
            setLockSourceNonce(last.lock);
          }
        }
        setSubTab(next);
      }}>
        {isMobile ? (
          <NetworkMobileBar
            subTab={subTab}
            hasChinaDock={hasDesktopChinaDock}
            srcHostId={srcHostId}
            onChangeSrcHostId={pickSourceManually}
            netHosts={mobileNetHostOptions}
            relaySourceHostId={relaySourceHostId}
            onChangeRelaySourceHostId={(id) => {
              setRelaySourceHostId(id);
              if (netHosts.some((h) => h.id === id)) pickSourceManually(id);
            }}
            agentHosts={mobileAgentHostOptions}
            chinaProto={effectiveChinaProto}
            onChangeChinaProto={switchChinaProto}
            chinaHasTCP={chinaHasTCP}
            chinaHasICMP={chinaHasICMP}
            proto={proto}
            onChangeProto={setProto}
            family={family}
            onChangeFamily={setFamily}
            metricStat={metricStat}
            onChangeMetricStat={setMetricStat}
            timeRange={timeRange}
            onChangeTimeRange={setTimeRange}
            refreshSec={refreshSec}
            onChangeRefreshSec={setRefreshSec}
            onManualRefresh={triggerManualOverviewRefresh}
            refreshTick={refreshTick}
          />
        ) : (
          <div className="flex items-center gap-2 text-xs shrink-0">
            {subTab === 'relay' ? (
              <SelectDropdown
                value={relaySourceHostId}
                onChange={(id) => {
                  setRelaySourceHostId(id);
                  if (netHosts.some((h) => h.id === id)) pickSourceManually(id);
                }}
                prefix="起点:"
                placeholder="选择起点节点"
                className="min-w-[180px]"
                options={groupedAgentHostOptions}
              />
            ) : (
              <>
                {subTab !== 'global' && !hasDesktopChinaDock && (
                  <SelectDropdown
                    value={srcHostId}
                    onChange={pickSourceManually}
                    prefix={subTab === 'china' && chinaSourceTour ? '轮播源:' : '源:'}
                    placeholder="选择观测源"
                    className="min-w-[164px] max-w-[210px]"
                    options={groupedNetHostOptions}
                  />
                )}
                <TimeRangePicker
                  value={timeRange}
                  onChange={setTimeRange}
                  refreshSec={refreshSec}
                  onRefreshSecChange={setRefreshSec}
                  onManualRefresh={triggerManualOverviewRefresh}
                />
              </>
            )}
          </div>
        )}
      </NetworkHeader>

      {subTab === 'china' && allChinaEntries.length > 0 && (
        <ChinaIspClockRunner
          store={chinaIspStore}
          availableIsps={chinaSourceTour ? tourIsps : availableChinaIsps}
          sourceTour={chinaSourceTour}
          onNextSource={chinaSourceTour && chinaSourceIDs.length > 1 ? advanceChinaSource : undefined}
          enabled={!showNetSkeleton && !chinaTrace && !chinaHealthOpen}
          itemHealthMap={chinaIspHealthMap}
          resetKey={`${srcHostId}|${effectiveChinaProto}|${effectiveChinaFamily}|${chinaTourEpoch}`}
        />
      )}

      <div className="hm-network-notices space-y-2 empty:hidden">
        {/* 源节点 ICMP 能力缺失友好提示（仅在当前视图实际启用 ICMP 探测时展示） */}
        {srcHostObj &&
          (subTab === 'china' ? chinaISPICMPEnabled : subTab !== 'global' && proto === 'icmp') &&
          (!srcHostObj.capabilities?.icmp_v4_ok || !srcHostObj.capabilities?.icmp_v6_ok) && (
          <div className="hm-card-subtle px-3.5 py-2 text-[11px] text-[var(--hm-muted)] flex items-start sm:items-center gap-2">
            <AlertTriangle className="w-3.5 h-3.5 text-hm-warn shrink-0 mt-0.5 sm:mt-0" />
            <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 min-w-0 leading-relaxed">
              <span className="whitespace-nowrap">当前观测源 ICMP 能力：</span>
              <StatusPill
                tone={srcHostObj.capabilities?.icmp_v4_ok ? 'ok' : 'warn'}
                className="text-[10.5px] px-2 py-0"
              >
                IPv4 {srcHostObj.capabilities?.icmp_v4_ok ? '可用' : 'ICMP 不可用'}
              </StatusPill>
              <StatusPill
                tone={srcHostObj.capabilities?.icmp_v6_ok ? 'ok' : 'warn'}
                className="text-[10.5px] px-2 py-0"
              >
                IPv6 {srcHostObj.capabilities?.icmp_v6_ok ? '可用' : 'ICMP 不可用'}
              </StatusPill>
            </div>
          </div>
        )}

        {msg && (
          <div className="px-3.5 py-2.5 rounded-[14px] bg-hm-accent/12 border border-hm-accent/26 text-hm-accent text-xs flex items-center justify-between gap-2">
            <span>{msg}</span>
            <button
              type="button"
              onClick={() => setMsg('')}
              aria-label="关闭提示"
              className="p-1 rounded-full hover:bg-black/5 dark:hover:bg-white/10 transition-colors"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        )}
        {(compareError || geoError) && (
          <div role="status" className="hm-card px-3.5 py-2.5 text-xs text-hm-warn">
            {compareError || geoError} · 可点击刷新重试
          </div>
        )}
        {err && !(subTab === 'global' && globalLoadFailed) && (
          <div className="px-3.5 py-2.5 rounded-[14px] bg-hm-negative/12 border border-hm-negative/28 text-hm-error text-xs flex items-center justify-between gap-2">
            <span>{err}</span>
            <button
              type="button"
              onClick={() => setErr('')}
              aria-label="关闭错误提示"
              className="p-1 rounded-full hover:bg-black/5 dark:hover:bg-white/10 transition-colors"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        )}
      </div>

      {subTab === 'china' && (
        <div className="space-y-4">
          {showChinaSkeleton ? (
            <ChinaMatrixSkeleton
              label={pendingSourceName ? `正在加载 ${pendingSourceName} 四网...` : '正在加载四网矩阵数据...'}
            />
          ) : showChinaEmptyState ? (
            <div className="hm-card px-4 py-9 sm:p-12 text-center space-y-3">
              <h3 className="text-sm font-semibold text-[var(--hm-text)]">
                {noNetHosts ? '暂无开启网络探测的节点' : '当前观测源暂无四网监测'}
              </h3>
              <p className="text-xs text-[var(--hm-muted)] break-words">{chinaTargetHint}</p>
              {hasChinaTemplate && chinaSourceId && <TemplateEstimate plan={probePlan} />}
              {chinaTargetActions && (
                <div className="flex flex-wrap items-center justify-center gap-2">{chinaTargetActions}</div>
              )}
            </div>
          ) : (
            <>
              {(() => {
                const otherFam: 'ipv4' | 'ipv6' = effectiveChinaFamily === 'ipv4' ? 'ipv6' : 'ipv4';
                const otherSel =
                  otherFam === 'ipv6' ? chinaFamilyStats.v6Selected : chinaFamilyStats.v4Selected;
                const otherHas =
                  otherFam === 'ipv6' ? chinaFamilyStats.v6Total > 0 : chinaFamilyStats.v4Total > 0;
                const hasTrendContent = selectedLineItems.length > 0 || pinnedChinaHistograms.length > 0;
                const chinaSplitActive = (!!chinaTrace || hasTrendContent) && !chinaTrendDismissed;
                const backToChinaCharts = () => {
                  if (chinaTrace && !selectedLineItems.length && chinaTrace.sourceHostId === srcHostId) {
                    const entry = allChinaEntries.find(e => pinnedLineKey(srcHostId, e.lineMeta) === chinaTrace.lineKey);
                    if (entry) toggleCompareTarget(entry.lineMeta);
                  }
                  setChinaTraceKey('');
                };
                const handleCloseChinaTrend = () => {
                  setChinaTraceKey('');
                  setSelectedLines([]);
                  if (pinnedLines.length > 0 || pinnedChinaHistograms.length > 0) {
                    setChinaTrendDismissed(true);
                  } else {
                    setChinaTrendDismissed(false);
                  }
                };

                const desktopTopOverlay = (healthButton: React.ReactNode) => (
                  <GlobeToolbar
                    family={
                      <SegmentedControl
                        size="xs"
                        mono
                        value={effectiveChinaFamily}
                        onChange={(v) => handleSwitchChinaFamily(v as 'ipv4' | 'ipv6')}
                        aria-label="切换 IPv4 或 IPv6 回国路由与四网矩阵"
                        options={[
                          {
                            value: 'ipv4',
                            label: 'IPv4',
                            badge: chinaFamilyStats.v4Selected || undefined,
                            disabled: chinaFamilyStats.v4Total === 0 && chinaFamilyStats.v6Total > 0,
                          },
                          {
                            value: 'ipv6',
                            label: 'IPv6',
                            badge: chinaFamilyStats.v6Selected || undefined,
                            disabled: chinaFamilyStats.v6Total === 0 && chinaFamilyStats.v4Total > 0,
                          },
                        ]}
                      />
                    }
                    navigation={
                      <ConnectedChinaIspStrip
                        store={chinaIspStore}
                        availableIsps={availableChinaIsps}
                        ispHealthMap={chinaIspHealthMap}
                        preferHoveredIsp
                      />
                    }
                    source={
                      <GroupedSourceDock groups={chinaSourceGroups} count={chinaSourceIDs.length} currentSourceId={srcHostId}
                        renderPill={(host, close) => (
                          <NetworkSourcePill key={host.id} name={host.name} iata={host.iata}
                            multiple={chinaSourceIDs.length > 1} isLockedActive={!chinaSourceTour && host.id === srcHostId}
                            isAutoPlaying={chinaSourceTour && host.id === srcHostId}
                            onClick={() => {
                              if (!chinaSourceTour && host.id === srcHostId) clearChinaSource();
                              else pickSourceManually(host.id);
                              close?.();
                            }} />
                        )} />
                    }
                    selection={<>
                      {chinaISPICMPEnabled && (
                        <SegmentedControl
                          size="xs"
                          mono
                          value={effectiveChinaProto}
                          onChange={switchChinaProto}
                          options={[
                            { value: 'tcp', label: 'TCP', disabled: !chinaHasTCP && chinaHasICMP },
                            { value: 'icmp', label: 'ICMP', disabled: !chinaHasICMP && chinaHasTCP },
                          ]}
                        />
                      )}
                      {otherSel > 0 && otherHas && (
                        <button
                          type="button"
                          onClick={() => handleSwitchChinaFamily(otherFam)}
                          className="inline-flex items-center gap-1 px-2.5 py-0.5 rounded-full text-[10.5px] font-medium font-mono bg-hm-accent/10 text-hm-accent hover:bg-hm-accent/16 transition whitespace-nowrap tabular-nums cursor-pointer"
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
                          onClick={() => {
                            setChinaTraceKey('');
                            setSelectedLines([]);
                            setChinaTrendDismissed(false);
                          }}
                          className="tabular-nums"
                        >
                          清空 ({selectedLines.length})
                        </GlassButton>
                      )}
                    </>}
                    options={<>
                      {chinaTargetActions}
                      {healthButton}
                      {chinaSourceIDs.length > 1 && (
                        <ChinaSourceTourButton store={chinaIspStore} touring={chinaSourceTour}
                          onPlay={clearChinaSource} onPause={() => {
                            setChinaSourceTour(false);
                            chinaIspStore.setAutoCycle(false);
                          }} />
                      )}
                      {chinaTrendDismissed && (chinaTrace || hasTrendContent) && (
                        <button
                          type="button"
                          onClick={() => setChinaTrendDismissed(false)}
                          className="inline-flex items-center gap-1.5 rounded-full border border-hm-accent/35 bg-hm-accent/10 px-2.5 py-1 text-[11px] leading-none font-medium text-hm-accent hover:bg-hm-accent/16 whitespace-nowrap shrink-0 tabular-nums transition cursor-pointer"
                        >
                          <Activity className="size-3 shrink-0" />
                          <span>{chinaTrace ? 'MTR' : '趋势 (' + selectedLineItems.length + ')'}</span>
                        </button>
                      )}
                      <SegmentedControl
                        size="xs"
                        mono
                        value={metricStat}
                        onChange={setMetricStat}
                        options={[
                          { value: 'p50', label: 'P50' },
                          { value: 'p95', label: 'P95' },
                          { value: 'max', label: 'MAX' },
                        ]}
                      />
                    </>}
                  />
                );
                const trendMeta = (
                  <>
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
                      {chinaCrossSource.isCrossSource && (
                        <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                          <span className="text-[var(--hm-muted)]">跨源对比:</span>
                          {Array.from(chinaCrossSource.colorBySourceId.entries()).map(([sid, col]) => {
                            const sName = hostNameMap.get(sid) || selectedLineItems.find((x) => x.sourceHostId === sid)?.sourceHostName || sid;
                            const sIata = hostIATAMap.get(sid);
                            return (
                              <span
                                key={sid}
                                className="inline-flex items-center gap-1 h-5 px-2 rounded-full border text-[10.5px] font-medium whitespace-nowrap"
                                style={{ borderColor: `${col}55`, backgroundColor: `${col}14`, color: col }}
                              >
                                <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ backgroundColor: col }} />
                                <span className="truncate max-w-[160px]">{sName}</span>
                                {sIata && <span className="font-mono text-[9.5px] opacity-80">{sIata}</span>}
                              </span>
                            );
                          })}
                        </div>
                      )}
                      {compareLoading && <StatusPill tone="info" dot pulse>加载中...</StatusPill>}
                  </>
                );

                const renderTrendCharts = () => (
                  <>
                    {selectedLineItems.length > 0 && (
                      chinaChartMode === 'overlay' ? (
                        <Suspense fallback={<ChartLoadingSkeleton height={isMobile ? 220 : 330} label="正在加载叠加折线图…" />}>
                          <ChinaISPOverlayChart
                            lines={selectedLineItems}
                            fromMs={compareWindow.fromMs}
                            toMs={compareWindow.toMs}
                            metricStat={metricStat}
                            lightTheme={isLightTheme}
                            height={isMobile ? 220 : 330}
                            peakClip={peakClip}
                            onPeakClipChange={setPeakClip}
                            fullscreenTitle={`四网延迟同屏叠加对比（${rangeLabelText}）`}
                            fullscreenSubtitle={
                              overlaySourceCount > 1
                                ? `跨源同屏对比 · ${overlaySourceCount} 台观测源 · ${selectedLineItems.length} 条曲线`
                                : srcHostObj?.name || overview?.source_host_name || undefined
                            }
                            onTimeRangeSelect={handleTimeRangeSelect}
                            onHoverLineKey={handleHoverChinaTrendLineKey}
                            onHiddenKeysChange={setHiddenChinaLines}
                          />
                        </Suspense>
                      ) : (
                        <Suspense fallback={<ChartLoadingSkeleton height={isMobile ? 220 : 300} label="正在加载波动趋势图…" />}>
                          <SmokePingChart
                            lines={selectedLineItems}
                            fromMs={compareWindow.fromMs}
                            toMs={compareWindow.toMs}
                            metricStat={metricStat}
                            peakClip={peakClip}
                            onPeakClipChange={setPeakClip}
                            scatterClipRange={chinaHistClipRange}
                            onClearScatterClipRange={handleClearChinaHistClip}
                            onTimeRangeSelect={handleTimeRangeSelect}
                            onHoverLine={handleHoverChinaTrendLine}
                          />
                        </Suspense>
                      )
                    )}
                  </>
                );

                const renderHistograms = () => (
                  <>
                    {selectedLineItems.length > 0 && (
                      <Suspense fallback={<ChartLoadingSkeleton height={220} label="正在加载延迟直方图…" />}>
                        <LatencyHistogram
                          surface="subcard"
                          lines={selectedLineItems}
                          title={`延迟分布直方图（${rangeLabelText}）`}
                          pinned={isActiveChinaHistPinned}
                          onTogglePin={handleTogglePinChinaHistogram}
                          resetClipNonce={chinaHistResetNonce}
                          onSettingsChange={(snap) =>
                            setChinaHistClipRange(snap.tailMode === 'clip' ? (snap.manualClipRange ?? null) : null)
                          }
                          onHoverLineKey={handleHoverChinaTrendLineKey}
                        />
                      </Suspense>
                    )}
                    {pinnedChinaHistograms.length > 0 && (
                      <Suspense fallback={null}>
                        <PinnedHistogramSection
                          surface="subcard"
                          cards={pinnedChinaHistograms}
                          getSamples={(l) => compareData[l.dataKey] || []}
                          resolveSourceName={(id, fb) => hostNameMap.get(id) || fb}
                          resolveHostIATA={(id, fb) => (id ? hostIATAMap.get(id) || fb : fb)}
                          rangeLabelText={rangeLabelText}
                          loading={compareLoading}
                          activeSamePinKey={activeChinaHistPinKey}
                          activeExtraLines={selectedLineItems}
                          activeExtraLabel="含当前直方图线路"
                          emptySameHint="切换观测源或调整上方四网选线后，这里将自动展开独立分卡与合并叠加对比。"
                          onUnpinCard={handleUnpinChinaHistogram}
                          onUpdateCardSettings={handleUpdateChinaHistogramSettings}
                          onClearAll={() => setPinnedChinaHistograms([])}
                          onHoverLineKey={handleHoverChinaTrendLineKey}
                        />
                      </Suspense>
                    )}
                  </>
                );

                const showHistogram = chinaDetailChart === 'histogram' || !selectedLineItems.length;
                const renderPanel = (split: ChinaISPStageTrendPanelContext) => (
                  <ChinaLinkPanel split={split} title={`链路质量分析（${rangeLabelText}）`}
                    mode={chinaChartMode} onMode={setChinaChartMode} meta={trendMeta} lines={selectedLineItems}
                    hidden={hiddenChinaLines}
                    trace={chinaTrace && { current: chinaTrace, targets: chinaTraceChoices,
                      onSelect: openChinaTrace, panel: renderChinaTrace(chinaTrace) }}
                    chart={showHistogram ? 'histogram' : 'trend'} onChart={setChinaDetailChart}
                    onClose={handleCloseChinaTrend} onBack={backToChinaCharts}>
                    {showHistogram ? renderHistograms() : renderTrendCharts()}
                  </ChinaLinkPanel>
                );

                return (
                  <ConnectedChinaGlobeAndMatrix
                    store={chinaIspStore}
                    availableIsps={availableChinaIsps}
                    chinaEntries={chinaEntries}
                    routeRecords={chinaRouteRecords}
                    analysisRoutes={chinaAnalysisRoutes}
                    traceMap={traceMap}
                    metricStat={metricStat}
                    metricLabel={metricLabel}
                    effectiveChinaFamily={effectiveChinaFamily}
                    effectiveChinaProto={effectiveChinaProto}
                    srcHostId={srcHostId}
                    selectedLines={selectedLines}
                    pinnedLines={pinnedLines}
                    overviewHealthGroups={overview?.health_groups}
                    chinaGlobeSource={chinaGlobeSource}
                    sourceMarkers={chinaMarkers}
                    onPickSource={pickSourceManually}
                    onClearSource={clearChinaSource}
                    sourceTour={chinaSourceTour}
                    isMobile={isMobile}
                    isSoftNetRefreshing={isSoftNetRefreshing || showNetSkeleton}
                    windowShortLabel={windowShortLabel}
                    onToggleCompareTarget={toggleCompareTarget}
                    onOpenTrace={openChinaTrace}
                    onHealthOpenChange={setChinaHealthOpen}
                    onFocusHealthGroup={handleFocusChinaHealthGroup}
                    onCompareHealthGroup={handleCompareChinaHealthGroup}
                    desktopTopOverlay={desktopTopOverlay}
                    splitActive={chinaSplitActive}
                    splitTrendPanel={chinaSplitActive && renderPanel}
                    onCollapse={() => setChinaTrendDismissed(true)}
                  />
                );
              })()}
            </>
          )}
        </div>
      )}

      {subTab === 'global' && (
        <div className="space-y-4">
            <GlobalGlobeStage
              open={geoPanelOpen}
              focusRequest={lockSourceNonce}
              toolbar={<GlobalMapToolbar region={geoFocusRegion} picker={geoSourcePicker}
                onRegionChange={next => { setGeoFocusRegion(next); setRegionFocusRequest(n => n + 1); }}
                observation={{
                  topology: globalTopology,
                  onChange: mode => mode === 'backbone' ? showBackbone() : pickGlobalSource(srcHostId),
                  endpoints: !geoPanelOpen && endpoints,
                  notice: globalNotice && !pendingDetails && (
                    <div className="hm-globe-strip mx-auto mt-1.5 w-fit max-w-full px-3 py-1.5 text-[11px]">{globalNotice}</div>
                  ),
                }}>
                <label className="inline-flex h-7 cursor-pointer items-center gap-2 whitespace-nowrap text-[11px] font-medium">
                  中国四网观测点
                  <Switch size="sm" aria-label="显示中国四网观测点" checked={showChinaPoints} onChange={toggleChinaPoints} />
                </label>
                {!showNetSkeleton && (
                  <LinkHealthButton
                    compact={isMobile}
                    groups={globalHealthGroups}
                    memberMetaMap={globalMemberMetaMap}
                    selectedMembers={selectedGlobalMemberIds}
                    onFocusGroup={handleFocusGlobalHealthGroup}
                    onCompareGroup={handleCompareGlobalHealthGroup}
                  />
                )}
                {isMobile && (
                  <button type="button" className="hm-pill-btn inline-flex size-7 items-center justify-center !p-0"
                    aria-label="地区排行与节点明细" title="地区排行与节点明细" aria-haspopup="dialog"
                    onClick={() => setGlobeSheet('ranking')}>
                    <ListOrdered size={15} />
                  </button>
                )}
                {compareButton}
              </GlobalMapToolbar>}
              onClose={closeObservation}
              panel={geoDetailPanel || pendingDetails}
              heading={endpoints}
            >
              {(insetRight, insetTop, controlsTop) => (
                <Suspense fallback={<GlobeLoadingPlaceholder height="100%" fullBleed label={globeLoadingLabel} />}>
                  <GlobalLiveGlobeHost
                    topology={globalTopology}
                    routeTargetId={geoActiveTarget ? lineKey(geoActiveTarget) : undefined}
                    onSelectTarget={selectMapTarget}
                    onSelectTrace={point => {
                      if (!point.targetHostId || !point.traceFamilies?.length) return;
                      const preferred = activeTrace?.targetHostId === point.targetHostId ? activeTrace.family : point.family;
                      const family = point.traceFamilies.find(f => f === preferred) ?? point.traceFamilies[0];
                      openRecordedTrace('host:' + point.targetHostId, family);
                    }}
                    source={mapSource}
                    targets={mapPoints}
                    backbone={backboneData}
                    onInspectSource={inspectMapSource} detailPanelOpen={geoPanelOpen} targetSourceId={awaitingGlobal ? undefined : loadedSrcHostId}
                    viewportInsetRight={insetRight} viewportInsetTop={insetTop} controlsTopOffset={controlsTop}
                    fitOverview
                    focusRegion={geoFocusRegion}
                    regionFocusRequest={regionFocusRequest}
                    metricLabel={metricLabel}
                    height="100%"
                    loading={showNetSkeleton || isSoftNetRefreshing}
                    loadingLabel={globeLoadingLabel}
                    selectedTargetId={selectedMapTargetId}
                    sourcePicker={geoSourcePicker}
                    liveFleet={liveFleet}
                    fallbackFleet={fleet}
                    onOpenChinaNet={handleJumpAdminChinaNet}
                    onOpenHostDetail={onSelectHost}
                    lockSourceNonce={lockSourceNonce}
                    onUnlockSource={showBackbone}
                  />
                </Suspense>
              )}
            </GlobalGlobeStage>
          <Sheet open={globeSheet === 'ranking'} title="地区排行与节点明细" onClose={() => setGlobeSheet(null)}>
            <div className="space-y-3.5">
              {/* 地区排行 / 节点明细合并单卡分段（默认 Top 10 + 展开全部，44px 行高） */}
              <div className="hm-card relative overflow-hidden p-3 space-y-2.5">
                {(showNetSkeleton || isSoftNetRefreshing) && (
                  <TopLoadingBar className="absolute top-0 inset-x-0" />
                )}
                <SegmentedControl
                  fill
                  size="xs"
                  value={mobileGeoListTab}
                  onChange={(v) => {
                    setMobileGeoListTab(v as 'cities' | 'targets');
                    setMobileGeoListExpanded(false);
                  }}
                  options={[
                    { value: 'cities', label: showNetSkeleton ? '地区排行' : `地区排行 (${sortedCities.length})` },
                    { value: 'targets', label: showNetSkeleton ? '节点明细' : `节点明细 (${sortedTargets.length})` },
                  ]}
                />

                {showNetSkeleton ? (
                  <RankListSkeleton rows={6} twoLine={mobileGeoListTab === 'targets'} mobile />
                ) : mobileGeoListTab === 'cities' ? (
                  <div className="space-y-1.5 text-xs tabular-nums">
                    {(mobileGeoListExpanded ? sortedCities : sortedCities.slice(0, 10)).map((c: any, idx: number) => {
                      const val = pickMetric(c);
                      const isSelCity = !!geoActiveTarget && !!c.iata && geoActiveTarget.iata === c.iata;
                      const cityCode = String(c.iata || '').trim().toUpperCase();
                      const cityEntry = cityCode
                        ? allGeoCityEntries.find((ce) => ce.iata === cityCode)
                        : undefined;
                      const cState = cityEntry
                        ? cityEntry.worstState
                        : effectiveAlertState(c?.health);
                      const cShowDot = isAlertState(cState) || cState === 'recovering';
                      const cSevere = isSevereState(cState);
                      const cMeta = cShowDot ? healthStateMeta(cState) : null;
                      const cWorst = cityEntry?.worstLine ?? c;
                      const cLiveP50 = cWorst?.live?.p50_ms > 0 ? Number(cWorst.live.p50_ms) : 0;
                      const cLoss = cWorst?.live?.loss_pct != null ? Number(cWorst.live.loss_pct) : c.loss_pct;
                      return (
                        <button
                          type="button"
                          key={`${c.city || c.iata}-${idx}`}
                          onClick={() => {
                            setGlobeSheet(null);
                            if (cSevere && cityEntry?.worstLine) handleSelectGeoTargetRow(cityEntry.worstLine);
                            else handleSelectGeoCityRow(c);
                          }}
                          className={`w-full min-h-[44px] px-3 py-2 rounded-[14px] flex items-center justify-between gap-2 text-left border transition-colors ${
                            isSelCity
                              ? 'bg-hm-accent/10 border-hm-accent/50'
                              : cSevere && cMeta
                                ? cMeta.cardClass
                                : 'bg-[var(--hm-surface-2)] border-[var(--hm-border)] active:bg-hm-accent/10'
                          }`}
                        >
                          <span className="inline-flex items-center gap-1.5 min-w-0 truncate text-[var(--hm-text)] font-medium">
                            <span className="text-[var(--hm-muted)] font-mono">{idx + 1}.</span>
                            {cMeta && (
                              <span
                                className={`size-1.5 rounded-full shrink-0 ${cMeta.dotClass}`}
                                aria-label={cMeta.label}
                              />
                            )}
                            <span className="truncate">{c.city || c.iata}</span>
                          </span>
                          <span
                            data-num-anim="metric"
                            className="font-mono font-bold shrink-0"
                            style={{
                              color: cSevere
                                ? healthStateColor(cState, isLightTheme)
                                : latencyColor(
                                    val,
                                    c.loss_pct,
                                    c.status,
                                    Boolean(cWorst?.health?.suppressed || c?.health?.suppressed)
                                  ),
                            }}
                          >
                            {cState === 'outage'
                              ? '中断'
                              : cSevere && cLiveP50 > 0
                                ? fmtLatency(cLiveP50, cLoss, '')
                                : fmtLatency(val, c.loss_pct, c.status)}
                          </span>
                        </button>
                      );
                    })}
                    {sortedCities.length === 0 && (
                      <div className="text-[var(--hm-muted)] py-6 text-center">暂无地区探测样本</div>
                    )}
                    {sortedCities.length > 10 && (
                      <GlassButton
                        size="md"
                        material="clear"
                        onClick={() => setMobileGeoListExpanded((v) => !v)}
                        icon={mobileGeoListExpanded ? <ChevronUp /> : <ChevronDown />}
                        iconPosition="start"
                        className="w-full text-xs text-hm-accent"
                      >
                        {mobileGeoListExpanded ? '收起列表' : `展开全部 (${sortedCities.length} 个地区)`}
                      </GlassButton>
                    )}
                  </div>
                ) : (
                  <div className="space-y-1.5 text-xs tabular-nums">
                    {(mobileGeoListExpanded ? sortedTargets : sortedTargets.slice(0, 10)).map((t: any, idx: number) => {
                      const k = lineKey(t);
                      const isUnavail = t.status === 'icmp_unavailable';
                      const val = pickMetric(t);
                      const isSel = !!geoActiveTarget && lineKey(geoActiveTarget) === k;
                      const tSup = Boolean(t?.health?.suppressed);
                      const tState = effectiveAlertState(t?.health);
                      const tShowDot = isAlertState(tState) || tState === 'recovering';
                      const tSevere = isSevereState(tState);
                      const tMeta = tShowDot ? healthStateMeta(tState) : null;
                      const tLiveP50 = t?.live?.p50_ms > 0 ? Number(t.live.p50_ms) : 0;
                      const tLiveLoss = t?.live?.loss_pct != null ? Number(t.live.loss_pct) : t.loss_pct;
                      const tRatio = t?.health?.ratio > 0 ? Number(t.health.ratio) : 0;
                      return (
                        <button
                          type="button"
                          key={k}
                          onClick={() => { setGlobeSheet(null); handleSelectGeoTargetRow(t); }}
                          className={`w-full min-h-[44px] px-3 py-2 rounded-[14px] flex items-center justify-between gap-2 text-left border transition-colors ${
                            isSel
                              ? 'bg-hm-accent/10 border-hm-accent/50'
                              : tSevere && tMeta
                                ? tMeta.cardClass
                                : 'bg-[var(--hm-surface-2)] border-[var(--hm-border)] active:bg-hm-accent/10'
                          }`}
                        >
                          <div className="min-w-0 flex-1">
                            <div className="inline-flex items-center gap-1.5 max-w-full text-[var(--hm-text)] font-medium">
                              <span className="text-[var(--hm-muted)] font-mono shrink-0">{idx + 1}.</span>
                              {tMeta && (
                                <span
                                  className={`size-1.5 rounded-full shrink-0 ${tMeta.dotClass}`}
                                  aria-label={tMeta.label}
                                />
                              )}
                              <span className="truncate">{t.target_name}</span>
                            </div>
                            <div className="text-[10.5px] font-mono text-[var(--hm-muted)] mt-0.5 truncate">
                              {(t.protocol || '').toUpperCase()} · {t.family} ·{' '}
                              {isUnavail ? (
                                'ICMP 不可用'
                              ) : tSevere && tMeta ? (
                                <>
                                  <span className={tMeta.textClass}>{tMeta.shortLabel}</span>
                                  {t.health?.started_at_ms && (
                                    <LiveDurationLabel startedAtMs={t.health.started_at_ms} prefix=" " />
                                  )}
                                  {' · '}
                                  {windowShortLabel} {fmtLatency(val, t.loss_pct, t.status)}
                                </>
                              ) : (
                                <>
                                  PLR{' '}
                                  <span className={lossTextClassName(t.loss_pct, tSup)}>
                                    {formatLossPct(t.loss_pct)}
                                  </span>
                                </>
                              )}
                            </div>
                          </div>
                          <div className="text-right shrink-0">
                            <div
                              className="font-mono font-bold"
                              style={{
                                color: tSevere
                                  ? healthStateColor(tState, isLightTheme)
                                  : latencyColor(val, t.loss_pct, t.status, tSup),
                              }}
                            >
                              {tState === 'outage'
                                ? '中断'
                                : tSevere && tLiveP50 > 0
                                  ? fmtLatency(tLiveP50, tLiveLoss, '')
                                  : fmtLatency(val, t.loss_pct, t.status)}
                            </div>
                            {tSevere && tState !== 'outage' && tRatio >= 1.25 && tMeta && (
                              <div className={`text-[9.5px] font-mono font-semibold ${tMeta.textClass}`}>
                                ×{tRatio.toFixed(1)}
                              </div>
                            )}
                          </div>
                        </button>
                      );
                    })}
                    {sortedTargets.length === 0 && (
                      <div className="text-[var(--hm-muted)] py-6 text-center">请先配置探测目标或发起即时诊断</div>
                    )}
                    {sortedTargets.length > 10 && (
                      <GlassButton
                        size="md"
                        material="clear"
                        onClick={() => setMobileGeoListExpanded((v) => !v)}
                        icon={mobileGeoListExpanded ? <ChevronUp /> : <ChevronDown />}
                        iconPosition="start"
                        className="w-full text-xs text-hm-accent"
                      >
                        {mobileGeoListExpanded ? '收起列表' : `展开全部 (${sortedTargets.length} 个节点)`}
                      </GlassButton>
                    )}
                  </div>
                )}
              </div>

            </div>
          </Sheet>

          <Sheet open={globeSheet === 'pins' && hasGeoPins} title="固定对比" onClose={() => setGlobeSheet(null)}
            desktopMaxWidth="max-w-6xl" variant="full">
            <div className="space-y-4 pt-1">
              {/* A. 固定延迟面板对比区 */}
              {pinnedGeoLatency.length > 0 && (() => {
                const onlySameAsActive =
                  geoPinnedCompareItems.length === 1 &&
                  geoPanelOpen && geoDetailView === 'latency' && Boolean(geoInspect && geoActiveTarget) &&
                  geoPinnedCompareItems[0].key === activeGeoLatencyPinKey;
                const canIncludeActive = Boolean(
                  geoInspect && geoActiveTarget && activeGeoLatencyPinKey && !isActiveGeoLatencyPinned
                );
                return (
                  <div className="hm-card p-3.5 sm:p-4 space-y-3 border-hm-accent/30">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2 min-w-0">
                        <span className="inline-flex items-center gap-1.5 text-sm font-semibold tracking-tight text-[var(--hm-text)]">
                          <Pin className="w-3.5 h-3.5 text-hm-accent fill-current shrink-0" />
                          <span>固定延迟对比（{rangeLabelText}）</span>
                        </span>
                        <StatusPill tone="info" className="gap-1">
                          <span>已固定 {pinnedGeoLatency.length} 条</span>
                          <button
                            type="button"
                            onClick={() => setPinnedGeoLatency([])}
                            className="ml-0.5 text-[var(--hm-muted)] hover:text-hm-error transition-colors cursor-pointer"
                            title="清空全部固定延迟面板"
                            aria-label="清空全部固定延迟面板"
                          >
                            <X className="w-3 h-3" />
                          </button>
                        </StatusPill>
                        {geoLatencyCrossSource.isCrossSource && (
                          <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                            <span className="text-[var(--hm-muted)]">跨源:</span>
                            {Array.from(geoLatencyCrossSource.colorBySourceId.entries()).map(([sid, col]) => {
                              const sName =
                                hostNameMap.get(sid) ||
                                geoPinnedCompareItems.find((x) => x.sourceHostId === sid)?.sourceHostName ||
                                sid;
                              const sIata = hostIATAMap.get(sid);
                              return (
                                <span
                                  key={sid}
                                  className="inline-flex items-center gap-1 h-5 px-2 rounded-full border text-[10.5px] font-medium whitespace-nowrap"
                                  style={{ borderColor: `${col}55`, backgroundColor: `${col}14`, color: col }}
                                >
                                  <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ backgroundColor: col }} />
                                  <span className="truncate max-w-[160px]">{sName}</span>
                                  {sIata && <span className="font-mono text-[9.5px] opacity-80">{sIata}</span>}
                                </span>
                              );
                            })}
                          </div>
                        )}
                        {geoSeriesLoading && <StatusPill tone="info" dot pulse>同步中...</StatusPill>}
                      </div>

                      <div className="flex flex-wrap items-center gap-2 shrink-0">
                        {canIncludeActive && (
                          <div className="inline-flex items-center [&_label_span]:text-[11.5px] [&_label_span]:font-medium [&_label_span]:text-[var(--hm-muted)] whitespace-nowrap">
                            <Checkbox
                              size="sm"
                              checked={geoPinIncludeActive}
                              onChange={setGeoPinIncludeActive}
                              label="含当前查看线路"
                            />
                          </div>
                        )}
                        {!onlySameAsActive && geoPinnedCompareItems.length > 1 && (
                          <SegmentedControl
                            size="xs"
                            value={geoPinChartMode}
                            onChange={setGeoPinChartMode}
                            options={[
                              { value: 'smokeping', label: 'SmokePing 分图' },
                              { value: 'overlay', label: '同屏叠加' },
                            ]}
                          />
                        )}
                      </div>
                    </div>

                    {onlySameAsActive ? (
                      <div className="px-3.5 py-2.5 hm-card-subtle text-xs text-[var(--hm-muted)] flex flex-wrap items-center justify-between gap-2">
                        <span>
                          当前查看的 <b className="text-[var(--hm-text)]">{geoPinnedCompareItems[0].label}</b>（
                          {formatProtocolFamilyTag(geoPinnedCompareItems[0].protocol, geoPinnedCompareItems[0].family)}
                          ）已固定。切换观测源主机、目标节点或 IPv4/IPv6 后，这里将自动展开同屏并排与叠加对比。
                        </span>
                      </div>
                    ) : geoPinChartMode === 'overlay' && geoPinnedCompareItems.length > 1 ? (
                      <div className="space-y-2.5">
                        <Suspense fallback={<ChartLoadingSkeleton height={isMobile ? 210 : 320} label="正在加载叠加折线图…" />}>
                          <LazyGeoPinnedOverlayPanel
                            lines={geoPinnedCompareItems}
                            hiddenKeys={geoOverlayHiddenKeys}
                            onToggleKey={toggleGeoOverlayLegendKey}
                            fromMs={geoWindow.fromMs}
                            toMs={geoWindow.toMs}
                            metricStat={metricStat}
                            peakClip={peakClip}
                            onPeakClipChange={setPeakClip}
                            isMobile={isMobile}
                            isLightTheme={isLightTheme}
                            rangeLabelText={rangeLabelText}
                            isCrossSource={geoLatencyCrossSource.isCrossSource}
                            sourceCount={geoLatencyCrossSource.sourceCount}
                            onTimeRangeSelect={handleTimeRangeSelect}
                          />
                        </Suspense>
                        <Suspense fallback={<ChartLoadingSkeleton height={220} label="正在加载延迟直方图…" />}>
                          <LatencyHistogram
                            surface="subcard"
                            lines={geoPinnedCompareItems}
                            title={`固定对比延迟分布直方图（${rangeLabelText}）`}
                            pinned={isGeoPinnedCompareHistPinned}
                            onTogglePin={handleTogglePinGeoCompareHistogram}
                          />
                        </Suspense>
                      </div>
                    ) : (
                      <div className="space-y-3">
                        <Suspense fallback={<ChartLoadingSkeleton height={isMobile ? 220 : 300} label="正在加载波动趋势图…" />}>
                          <SmokePingChart
                            lines={geoPinnedCompareItems}
                            fromMs={geoWindow.fromMs}
                            toMs={geoWindow.toMs}
                            metricStat={metricStat}
                            defaultAlignAxes={geoPinnedCompareItems.length >= 2}
                            peakClip={peakClip}
                            onPeakClipChange={setPeakClip}
                            scatterClipRange={geoPinnedCompareItems.length >= 2 ? geoCompareHistClipRange : null}
                            onClearScatterClipRange={handleClearGeoCompareHistClip}
                            onTimeRangeSelect={handleTimeRangeSelect}
                          />
                        </Suspense>
                        {geoPinnedCompareItems.length >= 2 && (
                          <Suspense fallback={<ChartLoadingSkeleton height={220} label="正在加载延迟直方图…" />}>
                            <LatencyHistogram
                              lines={geoPinnedCompareItems}
                              title={`固定对比延迟分布直方图（${rangeLabelText}）`}
                              pinned={isGeoPinnedCompareHistPinned}
                              onTogglePin={handleTogglePinGeoCompareHistogram}
                              resetClipNonce={geoCompareHistResetNonce}
                              onSettingsChange={(snap) =>
                                setGeoCompareHistClipRange(
                                  snap.tailMode === 'clip' ? (snap.manualClipRange ?? null) : null
                                )
                              }
                            />
                          </Suspense>
                        )}
                      </div>
                    )}
                  </div>
                );
              })()}

              {/* B. 固定延迟直方图对比区（支持独立分卡、并排双栏与合并叠加，跨源自动分配源专属色标） */}
              {pinnedGeoHistograms.length > 0 && (
                <Suspense fallback={null}>
                  <PinnedHistogramSection
                    cards={pinnedGeoHistograms}
                    getSamples={getGeoHistogramSamples}
                    resolveSourceName={(id, fb) => hostNameMap.get(id) || fb}
                    resolveHostIATA={(id, fb) => (id ? hostIATAMap.get(id) || fb : fb)}
                    rangeLabelText={rangeLabelText}
                    loading={geoSeriesLoading}
                    activeSamePinKey={
                      geoPanelOpen && geoDetailView === 'latency' && geoInspect && geoActiveTarget && geoDetailChartTab === 'histogram' ? activeGeoHistPinKey : ''
                    }
                    activeExtraLines={geoInspect && geoActiveTarget ? geoHistogramLines : []}
                    activeExtraLabel="含当前查看线路"
                    emptySameHint="切回趋势图、切换观测源/目标/协议栈或关闭详情后，这里将自动展开独立分卡与合并叠加对比。"
                    onUnpinCard={handleUnpinGeoHistogram}
                    onUpdateCardSettings={handleUpdateGeoHistogramSettings}
                    onClearAll={() => setPinnedGeoHistograms([])}
                  />
                </Suspense>
              )}

              {pinnedGeoBandwidth.length > 0 && <div ref={attachBandwidth} />}
            </div>
          </Sheet>

          {pinnedGeoBandwidth.length > 0 && createPortal(
              (() => {
                const otherPinnedBw = pinnedGeoBandwidth.filter(
                  (p) => !geoPanelOpen || geoDetailView !== 'bandwidth' || !activeGeoBwContext || p.pinKey !== activeGeoBwContext.pinKey
                );
                const onlyActiveBwPinned =
                  pinnedGeoBandwidth.length === 1 && otherPinnedBw.length === 0 && Boolean(activeGeoBwContext);
                // 汇总用于横向速览表的全部测速条目（所有固定项 + 当前查看且未固定的活跃测速结果）
                const summaryBwRows = [
                  ...pinnedGeoBandwidth.map((p) => ({ ...p, isPinned: true })),
                  ...(activeGeoBwContext && !isActiveGeoBwPinned && activeGeoBwSnap.result
                    ? [
                        {
                          ...activeGeoBwContext,
                          routeMode: activeGeoBwSnap.routeMode,
                          protocol: activeGeoBwSnap.protocol,
                          durationSec: activeGeoBwSnap.durationSec,
                          targetMbps: activeGeoBwSnap.targetMbps,
                          result: activeGeoBwSnap.result,
                          isPinned: false,
                        },
                      ]
                    : []),
                ];
                return (
                  <div className="hm-card p-3.5 sm:p-4 space-y-3 border-hm-accent/30">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2 min-w-0">
                        <span className="inline-flex items-center gap-1.5 text-sm font-semibold tracking-tight text-[var(--hm-text)]">
                          <ArrowDownUp className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                          <span>固定测速对比</span>
                        </span>
                        <StatusPill tone="info" className="gap-1">
                          <Pin className="w-3 h-3 fill-current shrink-0" />
                          <span>已固定 {pinnedGeoBandwidth.length} 组</span>
                          <button
                            type="button"
                            onClick={() => setPinnedGeoBandwidth([])}
                            className="ml-0.5 text-[var(--hm-muted)] hover:text-hm-error transition-colors cursor-pointer"
                            title="清空全部固定测速面板"
                            aria-label="清空全部固定测速面板"
                          >
                            <X className="w-3 h-3" />
                          </button>
                        </StatusPill>
                        {geoBwCrossSource.isCrossSource && (
                          <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                            <span className="text-[var(--hm-muted)]">跨源:</span>
                            {Array.from(geoBwCrossSource.colorBySourceId.entries()).map(([sid, col]) => {
                              const sName =
                                hostNameMap.get(sid) ||
                                pinnedGeoBandwidth.find((x) => x.sourceHostId === sid)?.sourceHostName ||
                                sid;
                              const sIata = hostIATAMap.get(sid);
                              return (
                                <span
                                  key={sid}
                                  className="inline-flex items-center gap-1 h-5 px-2 rounded-full border text-[10.5px] font-medium whitespace-nowrap"
                                  style={{ borderColor: `${col}55`, backgroundColor: `${col}14`, color: col }}
                                >
                                  <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ backgroundColor: col }} />
                                  <span className="truncate max-w-[160px]">{sName}</span>
                                  {sIata && <span className="font-mono text-[9.5px] opacity-80">{sIata}</span>}
                                </span>
                              );
                            })}
                          </div>
                        )}
                      </div>
                    </div>

                    {/* 多组对比横向速览表（≥ 2 条时自动展开，去程/回程/协议栈/路径/重传一目了然） */}
                    {summaryBwRows.length >= 2 && (
                      <div className="overflow-x-auto rounded-[14px] border border-[var(--hm-border)] bg-[var(--hm-surface-2)]">
                        <table className="w-full text-xs tabular-nums hm-table">
                          <thead className="text-[11px] text-[var(--hm-muted)] border-b border-[var(--hm-border)]">
                            <tr>
                              <th className="py-2 px-3 text-left font-medium">测速路径（源 → 目标）</th>
                              <th className="py-2 px-2.5 text-left font-medium">路径 / 协议栈</th>
                              <th className="py-2 px-2.5 text-right font-medium">去程 (A→B)</th>
                              <th className="py-2 px-2.5 text-right font-medium">回程 (B→A)</th>
                              <th className="py-2 px-2.5 text-right font-medium">重传 / 丢包</th>
                              <th className="py-2 px-3 text-right font-medium">算法 / 时长</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[var(--hm-border)]">
                            {summaryBwRows.map((row) => {
                              const col = geoBwCrossSource.colorBySourceId.get(row.sourceHostId);
                              const fwd = row.result?.forward;
                              const rev = row.result?.reverse;
                              const protoUp = (row.result?.protocol || row.protocol || 'tcp').toUpperCase();
                              const famRaw =
                                row.result?.direct_family ||
                                fwd?.segments?.[0]?.family ||
                                row.directFamily;
                              const famDisp = famRaw === 'ipv6' ? 'IPv6' : famRaw === 'ipv4' ? 'IPv4' : '';
                              const isUdp = protoUp === 'UDP';
                              const fmtUdpLoss = (dir: any) =>
                                typeof dir?.loss_pct === 'number' && Number.isFinite(dir.loss_pct)
                                  ? `${dir.loss_pct.toFixed(1)}%`
                                  : '—';
                              const lossOrRetrans = isUdp
                                ? `${fmtUdpLoss(fwd)} / ${fmtUdpLoss(rev)}`
                                : `${fwd ? formatRetrans(fwd.retransmits) : '—'} / ${rev ? formatRetrans(rev.retransmits) : '—'}`;
                              const cc = !isUdp ? formatCCAlgo(fwd?.cc_algo || rev?.cc_algo) : 'UDP';
                              return (
                                <tr key={`${row.pinKey}-${row.isPinned ? 'p' : 'a'}`}>
                                  <td className="py-2 px-3">
                                    <div className="flex items-center gap-1.5 min-w-0">
                                      {col && (
                                        <span
                                          className="w-2 h-2 rounded-full shrink-0"
                                          style={{ backgroundColor: col }}
                                        />
                                      )}
                                      {row.isPinned && (
                                        <Pin className="w-3 h-3 text-hm-accent fill-current shrink-0" />
                                      )}
                                      <span className="font-medium text-[var(--hm-text)] truncate max-w-[160px]">
                                        {row.sourceHostName}
                                      </span>
                                      {row.sourceIATA && (
                                        <span className="text-[10px] font-mono text-[var(--hm-muted)] shrink-0">
                                          ({row.sourceIATA})
                                        </span>
                                      )}
                                      <ArrowRight className="w-3 h-3 text-[var(--hm-muted)] shrink-0" />
                                      <span className="font-medium text-[var(--hm-text)] truncate max-w-[160px]">
                                        {row.targetHostName}
                                      </span>
                                      {row.targetIATA && (
                                        <span className="text-[10px] font-mono text-[var(--hm-muted)] shrink-0">
                                          ({row.targetIATA})
                                        </span>
                                      )}
                                    </div>
                                  </td>
                                  <td className="py-2 px-2.5 whitespace-nowrap">
                                    <div className="inline-flex items-center gap-1.5 font-mono text-[10.5px]">
                                      <StatusPill
                                        tone={row.routeMode === 'relay' ? 'warn' : 'neutral'}
                                        className="text-[10px] px-2 py-0"
                                      >
                                        {row.routeMode === 'relay'
                                          ? `经 ${row.relayIATA || row.relayHostName || '中继'}`
                                          : '直连'}
                                      </StatusPill>
                                      <StatusPill tone="info" className="text-[10px] font-mono px-2 py-0">
                                        {protoUp}
                                        {famDisp ? ` · ${famDisp}` : ''}
                                      </StatusPill>
                                    </div>
                                  </td>
                                  <td className="py-2 px-2.5 text-right font-mono font-semibold text-hm-accent whitespace-nowrap">
                                    {fwd && fwd.avg_mbps > 0 ? fmtMbps(fwd.avg_mbps) : row.result?.status === 'running' ? '测速中...' : '未测'}
                                  </td>
                                  <td className="py-2 px-2.5 text-right font-mono font-semibold text-hm-ok whitespace-nowrap">
                                    {rev && rev.avg_mbps > 0 ? fmtMbps(rev.avg_mbps) : row.result?.status === 'running' ? '测速中...' : '未测'}
                                  </td>
                                  <td className="py-2 px-2.5 text-right font-mono text-[var(--hm-muted)] whitespace-nowrap">
                                    {lossOrRetrans}
                                  </td>
                                  <td className="py-2 px-3 text-right font-mono text-[var(--hm-muted)] whitespace-nowrap">
                                    {cc} · {row.result?.duration_sec || row.durationSec}s
                                  </td>
                                </tr>
                              );
                            })}
                          </tbody>
                        </table>
                      </div>
                    )}

                    {onlyActiveBwPinned ? (
                      <div className="px-3.5 py-2.5 hm-card-subtle text-xs text-[var(--hm-muted)]">
                        当前查看的{' '}
                        <b className="text-[var(--hm-text)]">
                          {pinnedGeoBandwidth[0].sourceHostName} → {pinnedGeoBandwidth[0].targetHostName}
                        </b>{' '}
                        测速面板已固定。
                      </div>
                    ) : (
                      <div
                        className={`grid gap-3 ${
                          otherPinnedBw.length >= 2 ? 'grid-cols-1 xl:grid-cols-2' : 'grid-cols-1'
                        }`}
                      >
                        <Suspense fallback={<div className="hm-card p-6 text-center text-xs text-[var(--hm-muted)]">正在加载固定测速面板…</div>}>
                          {otherPinnedBw.map((p) => (
                            <BandwidthTestCard
                              key={p.pinKey}
                              compact
                              sourceHostId={p.sourceHostId}
                              sourceHostName={p.sourceHostName}
                              sourceIATA={p.sourceIATA}
                              sourceInboundEnabled={p.sourceInboundEnabled}
                              targetHostId={p.targetHostId}
                              targetHostName={p.targetHostName}
                              targetIATA={p.targetIATA}
                              targetInboundEnabled={p.targetInboundEnabled}
                              directFamily={p.directFamily}
                              relayHostId={p.relayHostId}
                              relayHostName={p.relayHostName}
                              relayIATA={p.relayIATA}
                              segmentAFamily={p.segmentAFamily}
                              segmentBFamily={p.segmentBFamily}
                              pinned
                              crossSourceMode
                              sourceAccentColor={geoBwCrossSource.colorBySourceId.get(p.sourceHostId)}
                              initialResult={p.result}
                              initialRouteMode={p.routeMode}
                              initialProtocol={p.protocol}
                              initialDurationSec={p.durationSec}
                              initialTargetMbps={p.targetMbps}
                              onTogglePin={() => togglePinGeoBandwidth(p)}
                              onSnapshotChange={(snap) => updatePinnedGeoBandwidthSnapshot(p.pinKey, snap)}
                            />
                          ))}
                        </Suspense>
                      </div>
                    )}
                  </div>
                );
              })(),
              bandwidthHost
          )}
        </div>
      )}

      {subTab === 'relay' && (
        <Suspense fallback={<div className="hm-card p-10 text-center text-xs text-[var(--hm-muted)]">正在加载中继路由配置…</div>}>
          <RelaySettingsView
            hosts={hosts}
            onlineHostIds={onlineHostIds}
            sourceHostId={relaySourceHostId}
            onChangeSourceHostId={(id) => {
              setRelaySourceHostId(id);
              if (netHosts.some((h) => h.id === id)) pickSourceManually(id);
            }}
            rules={relayRules}
            rulesStatus={relayRulesStatus}
            rulesError={relayRulesError}
            directLatencyByHostId={directLatencyByHostId}
            onRulesChanged={loadRelayRules}
          />
        </Suspense>
      )}

      {subTab === 'targets' && (
        <>
          {probePlan && <ProbeCapacityCard plan={probePlan} />}
          {chinaTargetActions && (
            <div className="hm-card flex flex-wrap items-center justify-between gap-3 p-3.5 text-xs">
              <div className="min-w-0 space-y-1">
                <h3 className="font-semibold text-[var(--hm-text)]">中国四网</h3>
                <p className="text-[var(--hm-muted)] break-words">{chinaTargetHint}</p>
              </div>
              <div className="flex flex-wrap gap-2">{chinaTargetActions}</div>
            </div>
          )}
          <MeshSyncForm hosts={hosts} onChanged={triggerManualOverviewRefresh} />
          {/* 按断点条件单份挂载：移动端 <768px 目标卡片列表 vs PC ≥768px 双栏表单与筛选表格 */}
          {isMobile ? (
          <div className="space-y-3">
            <div className="flex items-center justify-between gap-2">
              <div className="text-sm font-semibold text-[var(--hm-text)]">
                持续探测目标 <span className="font-mono text-xs text-[var(--hm-muted)]">({targets.length})</span>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                {targets.length > 0 && (
                  <GlassButton
                    size="sm"
                    material={mobileBatchMode ? 'tinted' : 'clear'}
                    onClick={() => {
                      if (mobileBatchMode) {
                        setMobileBatchMode(false);
                        setSelectedTargetIds(new Set());
                      } else {
                        setMobileBatchMode(true);
                      }
                    }}
                    className={
                      mobileBatchMode
                        ? '!px-3.5 text-xs hm-primary'
                        : '!px-3.5 text-xs'
                    }
                  >
                    {mobileBatchMode ? '完成' : '批量删除'}
                  </GlassButton>
                )}
                {!mobileBatchMode && (
                  <GlassButton
                    size="sm"
                    material="tinted"
                    onClick={openAddTargetSheet}
                    icon={<Plus />}
                    iconPosition="start"
                    className="!px-3.5 text-xs hm-primary"
                  >
                    新增目标
                  </GlassButton>
                )}
              </div>
            </div>

            {mobileBatchMode && targets.length > 0 && (
              <div className="hm-card p-3 flex items-center justify-between gap-2 text-xs">
                <div className="inline-flex items-center pl-1 [&_label_span]:text-xs [&_label_span]:font-medium [&_label_span]:text-[var(--hm-text)] tabular-nums">
                  <Checkbox
                    size="sm"
                    checked={mobileSelectionSummary.allVisibleSelected}
                    indeterminate={mobileSelectionSummary.someVisibleSelected}
                    onChange={() =>
                      setSelectedTargetIds((prev) => toggleVisibleSelection(prev, allTargetIds))
                    }
                    label={`全选 (${selectedTargetIds.size}/${targets.length})`}
                  />
                </div>
                <GlassButton
                  size="sm"
                  material="clear"
                  tone="danger"
                  disabled={selectedTargetIds.size === 0 || batchDeleting}
                  onClick={() => setBatchDeleteConfirmOpen(true)}
                  icon={<Trash2 />}
                  iconPosition="start"
                  className="!px-3.5 text-xs tabular-nums"
                >
                  删除 ({selectedTargetIds.size})
                </GlassButton>
              </div>
            )}

            {showNetSkeleton ? (
              <div className="hm-card relative overflow-hidden p-3 space-y-2.5">
                <TopLoadingBar className="absolute top-0 inset-x-0" />
                <div className="flex items-center justify-between px-0.5">
                  <Skeleton className="h-3.5 w-24" />
                  <LoadingPill inline compact label="正在加载目标..." />
                </div>
                <RankListSkeleton rows={6} twoLine mobile />
              </div>
            ) : targets.length === 0 ? (
              <div className="hm-card p-8 text-center text-xs text-[var(--hm-muted)] space-y-3.5">
                <div>当前观测源暂无已配置的持续探测目标</div>
                <GlassButton
                  size="md"
                  material="tinted"
                  onClick={openAddTargetSheet}
                  icon={<Plus />}
                  iconPosition="start"
                  className="hm-primary"
                >
                  添加第一个目标
                </GlassButton>
              </div>
            ) : (
              <div className="space-y-2">
                {targets.map((t) => {
                  const isChecked = selectedTargetIds.has(t.id);
                  return (
                    <div
                      key={t.id}
                      onClick={
                        mobileBatchMode
                          ? () => setSelectedTargetIds((prev) => toggleIdSelection(prev, t.id))
                          : undefined
                      }
                      className={`hm-card hm-cv-item p-3.5 flex items-start justify-between gap-3 text-xs transition-colors ${
                        mobileBatchMode ? 'cursor-pointer select-none' : ''
                      } ${
                        isChecked
                          ? 'bg-none border-hm-negative/40 bg-hm-negative/[0.05]'
                          : ''
                      }`}
                    >
                      {mobileBatchMode && (
                        <span
                          className="mt-0.5 shrink-0 inline-flex"
                          onClick={(e) => e.stopPropagation()}
                        >
                          <Checkbox
                            size="sm"
                            label=""
                            aria-label={`选择目标 ${t.name}`}
                            checked={isChecked}
                            onChange={() => setSelectedTargetIds((prev) => toggleIdSelection(prev, t.id))}
                          />
                        </span>
                      )}
                      <div className="min-w-0 flex-1 space-y-1.5">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="font-semibold text-sm text-[var(--hm-text)] break-words">
                            {t.name}
                          </span>
                          <StatusPill tone="info" className="font-mono text-[10px] uppercase px-2 py-0">
                            {t.protocol}
                          </StatusPill>
                          {t.protocol === 'tcp' && t.accept_rst && (
                            <StatusPill
                              tone="warn"
                              className="font-mono text-[10px] uppercase px-2 py-0"
                              title="已开启：收到对端 TCP RST 也计入有效延迟"
                            >
                              RST
                            </StatusPill>
                          )}
                          <StatusPill tone="neutral" className="font-mono text-[10px] uppercase px-2 py-0">
                            {t.address_family || 'ipv4'}
                          </StatusPill>
                        </div>
                        <div className="font-mono text-[11px] text-[var(--hm-muted)] break-all">
                          {probeEndpoint(t, hostNameMap.get(t.target_host_id))}
                        </div>
                        <ProbeTimingLine target={t} plan={probePlan} />
                      </div>
                      {!mobileBatchMode && (
                        <div className="flex items-center gap-1.5 shrink-0">
                          <button
                            type="button"
                            onClick={() => startEditTarget(t, true)}
                            aria-label={`编辑探测目标 ${t.name}`}
                            className="hm-icon-btn rounded-full border border-hm-accent/25 bg-hm-accent/10 text-hm-accent active:scale-95 transition shrink-0"
                          >
                            <Pencil className="w-4 h-4" />
                          </button>
                          <button
                            type="button"
                            onClick={() => setMobileDeleteTarget(t)}
                            aria-label={`删除探测目标 ${t.name}`}
                            className="hm-icon-btn rounded-full border border-hm-negative/25 bg-hm-negative/10 text-hm-error active:scale-95 transition shrink-0"
                          >
                            <Trash2 className="w-4 h-4" />
                          </button>
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}

            {/* 移动端全屏新建 / 编辑探测目标 Sheet */}
            <Sheet
              open={mobileAddTargetOpen}
              onClose={() => {
                setMobileAddTargetOpen(false);
                if (editingTarget) resetTargetForm();
              }}
              variant="full"
              desktop="none"
              title={editingTarget ? '编辑持续探测目标' : '新增持续探测目标'}
              subtitle={srcHostObj?.name ? `观测源：${srcHostObj.name}` : undefined}
              footer={
                <div className="w-full space-y-2">
                  {targetErrorHint}
                  <GlassButton
                    size="lg"
                    type="submit"
                    form="hm-mobile-add-target-form"
                    material="tinted"
                    disabled={addingTarget}
                    icon={editingTarget ? <Pencil /> : <Plus />}
                    iconPosition="start"
                    className="w-full hm-primary"
                  >
                    {addingTarget
                      ? editingTarget
                        ? '保存中...'
                        : '添加中...'
                      : editingTarget
                        ? '保存修改并热推送到 Agent'
                        : '添加并热推送到 Agent'}
                  </GlassButton>
                </div>
              }
            >
              <form id="hm-mobile-add-target-form" onSubmit={addTarget} className="space-y-3.5 text-xs">
                <div>
                  <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">目标类型</label>
                  <SelectDropdown
                    size="md"
                    sheetTitle="选择目标类型"
                    className="w-full"
                    value={newDstHost}
                    onChange={handleSelectTargetDstHost}
                    options={[
                      { value: '', label: '自定义外部地址（仅 TCP / ICMP，支持 CNAME）' },
                      ...agentHosts.map((h) => ({
                        value: h.id,
                        label: `已纳管节点: ${h.name}`,
                        sublabel: h.inbound?.enabled ? '支持 TLS 入站' : '无公网入站',
                      })),
                    ]}
                  />
                </div>

                <div>
                  <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">显示名称（可选）</label>
                  <input
                    value={newName}
                    onChange={(e) => setNewName(e.target.value)}
                    placeholder="便于识别的目标名称"
                    className="hm-input w-full h-11 px-3"
                  />
                </div>

                {targetAddressField}

                <div>
                  <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">探测协议</label>
                  <SegmentedControl
                    fill
                    size="sm"
                    value={newProto}
                    onChange={(v) => setNewProto(v as 'tls' | 'tcp' | 'icmp')}
                    options={[
                      ...(newDstHost ? [{ value: 'tls' as const, label: 'Agent TLS' }] : []),
                      { value: 'tcp' as const, label: 'TCPing' },
                      { value: 'icmp' as const, label: 'ICMP' },
                    ]}
                  />
                </div>

                <div>
                  <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">协议族</label>
                  <SegmentedControl
                    fill
                    size="sm"
                    value={editingTarget && newFamily === 'dual' ? 'ipv4' : newFamily}
                    onChange={(v) => setNewFamily(v as 'ipv4' | 'ipv6' | 'dual')}
                    options={
                      editingTarget
                        ? [
                            { value: 'ipv4', label: 'IPv4' },
                            { value: 'ipv6', label: 'IPv6' },
                          ]
                        : [
                            { value: 'ipv4', label: '仅 IPv4' },
                            { value: 'dual', label: 'IPv4 + IPv6' },
                            { value: 'ipv6', label: '仅 IPv6' },
                          ]
                    }
                  />
                </div>

                {newDstHost && newProto === 'tls' && (
                  <div className="p-3 hm-card-subtle text-[11px] text-[var(--hm-muted)] leading-relaxed">
                    Agent TLS 节点互测由两端共用，只需在任一观测源添加 1 条即可在双方视角同时展示。
                  </div>
                )}

                {newProto === 'tcp' && (
                  <div className="space-y-3">
                    {targetPortField}
                    <div className="p-3 hm-card-subtle flex items-start justify-between gap-3">
                      <div className="min-w-0 space-y-0.5">
                        <div className="text-xs font-medium text-[var(--hm-text)]">接受 TCP RST 计延迟</div>
                        <div className="text-[11px] text-[var(--hm-muted)] leading-relaxed">
                          将关闭端口返回的 RST（ECONNREFUSED）也计入有效 RTT；仅建议对已知闭口目标手动开启。
                        </div>
                      </div>
                      <span className="mt-0.5 shrink-0">
                        <Switch
                          size="sm"
                          label=""
                          aria-label="接受 TCP RST 计延迟"
                          checked={newAcceptRST}
                          onChange={setNewAcceptRST}
                        />
                      </span>
                    </div>
                  </div>
                )}
              </form>
            </Sheet>
          </div>
          ) : (
          <div className="grid grid-cols-1 lg:grid-cols-3 gap-4">
            <form
              onSubmit={addTarget}
              className={`hm-card p-5 space-y-3.5 text-xs h-fit transition-all ${
                editingTarget
                  ? 'border-hm-accent/45 ring-1 ring-hm-focus/20'
                  : ''
              }`}
            >
              <div className="flex items-center justify-between gap-2">
                <h3 className="text-sm font-semibold tracking-tight text-[var(--hm-text)]">
                  {editingTarget ? '编辑持续探测目标' : '新增持续探测目标'}
                </h3>
                {editingTarget && (
                  <GlassButton
                    size="sm"
                    material="clear"
                    onClick={resetTargetForm}
                    className="!px-2.5 text-xs"
                  >
                    取消编辑
                  </GlassButton>
                )}
              </div>
              <div>
                <label className="block text-[var(--hm-muted)] mb-1 font-medium">目标类型</label>
                <SelectDropdown
                  size="md"
                  className="w-full"
                  value={newDstHost}
                  onChange={handleSelectTargetDstHost}
                  options={[
                    { value: '', label: '自定义外部地址（仅 TCP / ICMP，支持 CNAME）' },
                    ...agentHosts.map((h) => ({
                      value: h.id,
                      label: `已纳管节点: ${h.name}`,
                      sublabel: h.inbound?.enabled ? '支持 TLS 入站' : '无公网入站',
                    })),
                  ]}
                />
              </div>

              <div>
                <label htmlFor="hm-pc-target-name" className="block text-[var(--hm-muted)] mb-1 font-medium">
                  显示名称（可选）
                </label>
                <input
                  id="hm-pc-target-name"
                  value={newName}
                  onChange={(e) => setNewName(e.target.value)}
                  placeholder="便于识别的目标名称"
                  className="hm-input w-full h-9 px-3"
                />
              </div>

              {targetAddressField}

              <div className="grid grid-cols-2 gap-2">
                <div>
                  <label className="block text-[var(--hm-muted)] mb-1 font-medium">探测协议</label>
                  <SelectDropdown
                    size="md"
                    className="w-full"
                    value={newProto}
                    onChange={(v) => setNewProto(v as 'tls' | 'tcp' | 'icmp')}
                    options={[
                      ...(newDstHost ? [{ value: 'tls', label: 'Agent TLS 真连接' }] : []),
                      { value: 'tcp', label: 'TCPing' },
                      { value: 'icmp', label: 'ICMP' },
                    ]}
                  />
                </div>
                <div>
                  <label className="block text-[var(--hm-muted)] mb-1 font-medium">协议族</label>
                  <SelectDropdown
                    size="md"
                    className="w-full"
                    value={editingTarget && newFamily === 'dual' ? 'ipv4' : newFamily}
                    onChange={(v) => setNewFamily(v as 'ipv4' | 'ipv6' | 'dual')}
                    options={
                      editingTarget
                        ? [
                            { value: 'ipv4', label: 'IPv4' },
                            { value: 'ipv6', label: 'IPv6' },
                          ]
                        : [
                            { value: 'ipv4', label: '仅 IPv4' },
                            { value: 'dual', label: 'IPv4 + IPv6 双栈' },
                            { value: 'ipv6', label: '仅 IPv6' },
                          ]
                    }
                  />
                </div>
              </div>

              {newDstHost && newProto === 'tls' && (
                <div className="p-2.5 hm-card-subtle text-[10.5px] text-[var(--hm-muted)] leading-relaxed">
                  Agent TLS 节点互测由两端共用，只需在任一观测源添加 1 条即可在双方视角同时展示。
                </div>
              )}

              {newProto === 'tcp' && (
                <div className="space-y-2.5">
                  {targetPortField}
                  <div className="p-3 hm-card-subtle flex items-start justify-between gap-3">
                    <div className="min-w-0 space-y-0.5">
                      <div className="text-[11.5px] font-medium text-[var(--hm-text)]">接受 TCP RST 计延迟</div>
                      <div className="text-[10.5px] text-[var(--hm-muted)] leading-relaxed">
                        关闭端口返回 RST（ECONNREFUSED）也计入有效 RTT；仅建议对已知闭口目标开启。
                      </div>
                    </div>
                    <span className="mt-0.5 shrink-0">
                      <Switch
                        size="sm"
                        label=""
                        aria-label="接受 TCP RST 计延迟"
                        checked={newAcceptRST}
                        onChange={setNewAcceptRST}
                      />
                    </span>
                  </div>
                </div>
              )}

              {targetErrorHint}
              <GlassButton
                size="md"
                type="submit"
                material="tinted"
                disabled={addingTarget}
                icon={editingTarget ? <Pencil /> : <Plus />}
                iconPosition="start"
                className="w-full hm-primary"
              >
                {addingTarget
                  ? editingTarget
                    ? '保存中...'
                    : '添加中...'
                  : editingTarget
                    ? '保存修改并热推送到 Agent'
                    : '添加并热推送到 Agent'}
              </GlassButton>
            </form>

            <div className="hm-card overflow-hidden lg:col-span-2 flex flex-col">
              <div className="px-4 py-3.5 border-b border-[var(--hm-border)] space-y-2.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <h3 className="text-sm font-semibold tracking-tight text-[var(--hm-text)]">当前观测源已配置探测目标</h3>
                    <StatusPill tone="info" className="font-mono">
                      {filteredPcTargets.length === targets.length
                        ? targets.length
                        : `${filteredPcTargets.length}/${targets.length}`}
                    </StatusPill>
                  </div>
                  <GlassInput
                    size="sm"
                    value={targetSearch}
                    onValueChange={setTargetSearch}
                    start={<Search className="text-[var(--hm-muted)]" />}
                    placeholder="搜索名称 / 地址 / 协议..."
                    clearLabel="清空"
                    aria-label="搜索探测目标"
                    className="w-60 max-w-full"
                  />
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                    {(
                      [
                        { key: 'all' as const, label: '全部', count: targetFilterCounts.all },
                        { key: 'custom' as const, label: '自定义外部', count: targetFilterCounts.custom },
                        { key: 'nodes' as const, label: '节点互测', count: targetFilterCounts.nodes },
                        { key: 'china' as const, label: '中国四网', count: targetFilterCounts.china },
                      ]
                    ).map((chip) => {
                      const active = targetCategoryFilter === chip.key;
                      return (
                        <button
                          key={chip.key}
                          type="button"
                          onClick={() => setTargetCategoryFilter(chip.key)}
                          className={`hm-pill-btn h-7 px-3 text-[11px] tabular-nums ${
                            active ? 'hm-pill-btn-active' : ''
                          }`}
                        >
                          <span>{chip.label}</span>
                          <span className="font-mono text-[10px] opacity-80">{chip.count}</span>
                        </button>
                      );
                    })}
                  </div>

                  {selectedTargetIds.size > 0 && (
                    <div className="flex items-center gap-2 text-[11px]">
                      <span className="text-[var(--hm-muted)] tabular-nums">
                        已选 <b className="text-[var(--hm-text)] font-mono">{selectedTargetIds.size}</b> 项
                      </span>
                      <GlassButton
                        size="sm"
                        material="clear"
                        onClick={() => setSelectedTargetIds(new Set())}
                        className="!px-3 text-xs"
                      >
                        取消选择
                      </GlassButton>
                      <GlassButton
                        size="sm"
                        material="clear"
                        tone="danger"
                        disabled={batchDeleting}
                        onClick={() => setBatchDeleteConfirmOpen(true)}
                        icon={<Trash2 />}
                        iconPosition="start"
                        className="!px-3.5 text-xs tabular-nums"
                      >
                        批量删除 ({selectedTargetIds.size})
                      </GlassButton>
                    </div>
                  )}
                </div>
              </div>

              <div className="overflow-x-auto">
                <table className="w-full text-xs hm-table">
                  <thead className="text-[var(--hm-muted)] border-b border-[var(--hm-border)]">
                    <tr>
                      <th className="py-2.5 pl-4 pr-1 w-10 text-left">
                        <span
                          className="inline-flex align-middle"
                          title={
                            pcSelectionSummary.someVisibleSelected
                              ? '已选中部分目标，点击全选当前列表'
                              : '全选当前列表中的探测目标'
                          }
                        >
                          <Checkbox
                            size="sm"
                            label=""
                            aria-label="全选当前可见探测目标"
                            checked={pcSelectionSummary.allVisibleSelected}
                            indeterminate={pcSelectionSummary.someVisibleSelected}
                            disabled={filteredPcTargets.length === 0}
                            onChange={() =>
                              setSelectedTargetIds((prev) => toggleVisibleSelection(prev, pcVisibleTargetIds))
                            }
                          />
                        </span>
                      </th>
                      <th className="py-2.5 px-3 text-left">名称</th>
                      <th className="py-2.5 px-3 text-left">协议</th>
                      <th className="py-2.5 px-3 text-left">目标地址</th>
                      <th className="py-2.5 px-3 text-left">协议栈</th>
                      <th className="py-2.5 px-4 text-right">操作</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--hm-border)]">
                    {filteredPcTargets.map((t) => {
                      const isEditing = editingTarget?.id === t.id;
                      const isSelected = selectedTargetIds.has(t.id);
                      return (
                        <tr
                          key={t.id}
                          className={`hm-cv-row ${
                            isEditing
                              ? 'bg-hm-accent/[0.08]'
                              : isSelected
                                ? 'bg-hm-negative/[0.05]'
                                : ''
                          }`}
                        >
                          <td className="py-2.5 pl-4 pr-1">
                            <span className="inline-flex align-middle">
                              <Checkbox
                                size="sm"
                                label=""
                                aria-label={`选择目标 ${t.name}`}
                                checked={isSelected}
                                onChange={() => setSelectedTargetIds((prev) => toggleIdSelection(prev, t.id))}
                              />
                            </span>
                          </td>
                          <td className="py-2.5 px-3 font-medium text-[var(--hm-text)]">{t.name}</td>
                          <td className="py-2.5 px-3">
                            <div className="inline-flex items-center gap-1.5">
                              <StatusPill tone="info" className="font-mono text-[10.5px] uppercase px-2 py-0">
                                {t.protocol}
                              </StatusPill>
                              {t.protocol === 'tcp' && t.accept_rst && (
                                <StatusPill
                                  tone="warn"
                                  className="font-mono text-[10px] uppercase px-2 py-0"
                                  title="已开启：收到对端 TCP RST 也计入有效延迟"
                                >
                                  RST
                                </StatusPill>
                              )}
                            </div>
                          </td>
                          <td className="py-2.5 px-3 font-mono text-[var(--hm-muted)]">
                            {probeEndpoint(t, hostNameMap.get(t.target_host_id))}
                            <ProbeTimingLine target={t} plan={probePlan} />
                          </td>
                          <td className="py-2.5 px-3">
                            <StatusPill tone="neutral" className="font-mono text-[10.5px] uppercase px-2 py-0">
                              {t.address_family || 'ipv4'}
                            </StatusPill>
                          </td>
                          <td className="py-2.5 px-4 text-right">
                            <div className="inline-flex items-center justify-end gap-1">
                              <button
                                type="button"
                                onClick={() => startEditTarget(t, false)}
                                className={`h-7 w-7 rounded-full inline-flex items-center justify-center transition-colors ${
                                  isEditing
                                    ? 'bg-hm-accent/18 text-hm-accent'
                                    : 'hover:bg-hm-accent/12 text-hm-accent'
                                }`}
                                title="编辑目标"
                                aria-label={`编辑探测目标 ${t.name}`}
                              >
                                <Pencil className="w-3.5 h-3.5" />
                              </button>
                              <button
                                type="button"
                                onClick={() => deleteTarget(t)}
                                className="h-7 w-7 rounded-full hover:bg-hm-negative/12 text-hm-error inline-flex items-center justify-center transition-colors"
                                title="删除目标"
                                aria-label={`删除探测目标 ${t.name}`}
                              >
                                <Trash2 className="w-3.5 h-3.5" />
                              </button>
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                    {showNetSkeleton && filteredPcTargets.length === 0 ? (
                      <TableRowsSkeleton rows={6} cols={6} />
                    ) : filteredPcTargets.length === 0 && (
                      <tr>
                        <td colSpan={6} className="py-10 text-center text-[var(--hm-muted)]">
                          {targets.length === 0 ? (
                            '当前观测源暂无已配置的持续探测目标'
                          ) : (
                            <div className="space-y-2.5">
                              <div>未找到匹配的探测目标</div>
                              <GlassButton
                                size="sm"
                                material="clear"
                                onClick={() => {
                                  setTargetCategoryFilter('all');
                                  setTargetSearch('');
                                }}
                                className="text-xs text-hm-accent"
                              >
                                重置筛选条件
                              </GlassButton>
                            </div>
                          )}
                        </td>
                      </tr>
                    )}
                  </tbody>
                </table>
              </div>
            </div>
          </div>
          )}

          {/* 单条删除探测目标二次确认弹窗（PC 与移动端统一 Liquid Glass Alert） */}
          <ConfirmGlassDialog
            open={Boolean(mobileDeleteTarget)}
            onOpenChange={(open) => {
              if (!open) setMobileDeleteTarget(null);
            }}
            title="确认删除探测目标"
            description={
              mobileDeleteTarget ? (
                <>
                  确定删除探测目标 <b className="text-[var(--hm-text)]">「{mobileDeleteTarget.name}」</b> 吗？删除后观测源将停止该项持续探测。
                </>
              ) : undefined
            }
            icon={<Trash2 className="text-hm-error" />}
            confirmLabel="确认删除"
            cancelLabel="取消"
            confirmVariant="solid"
            onConfirm={() => {
              if (mobileDeleteTarget) return executeDeleteTarget(mobileDeleteTarget);
            }}
          />

          {/* 批量删除探测目标二次确认弹窗（PC 与移动端统一 Liquid Glass Alert） */}
          <ConfirmGlassDialog
            open={batchDeleteConfirmOpen}
            onOpenChange={(open) => {
              if (!batchDeleting) setBatchDeleteConfirmOpen(open);
            }}
            title="确认批量删除探测目标"
            description={
              <>
                {srcHostObj?.name && (
                  <span className="block text-[11px] text-[var(--hm-muted)] mb-1">
                    观测源：{srcHostObj.name}
                  </span>
                )}
                确定批量删除选中的{' '}
                <b className="text-[var(--hm-text)] font-mono tabular-nums">{batchDeletePreview.total}</b>{' '}
                条持续探测目标吗？删除后将自动热推送配置到观测源 Agent 并停止对应探测。
              </>
            }
            icon={<Trash2 className="text-hm-error" />}
            confirmLabel={batchDeleting ? '删除中...' : `确认删除 (${batchDeletePreview.total})`}
            cancelLabel="取消"
            confirmVariant="solid"
            onConfirm={executeBatchDeleteTargets}
            extraContent={
              <div className="space-y-2.5 text-left">
                {batchDeletePreview.byProtocol.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    {batchDeletePreview.byProtocol.map((item) => (
                      <StatusPill key={item.protocol} tone="neutral" className="font-mono text-[11px]">
                        {item.protocol} × {item.count}
                      </StatusPill>
                    ))}
                  </div>
                )}

                {batchDeletePreview.chinaCount > 0 && (
                  <div className="p-2.5 rounded-[12px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn flex items-start gap-2 text-[11px] leading-relaxed">
                    <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                    <span>
                      所选条目中包含 <b className="font-mono">{batchDeletePreview.chinaCount}</b> 条「中国四网」探测目标，请确认是否一并删除。
                    </span>
                  </div>
                )}

                {batchDeletePreview.previewItems.length > 0 && (
                  <div className="rounded-[12px] border border-[var(--hm-border)] bg-[var(--hm-surface-2)] divide-y divide-[var(--hm-border)] max-h-44 overflow-y-auto">
                    {batchDeletePreview.previewItems.map((item) => (
                      <div key={item.id} className="px-3 py-2 flex items-center justify-between gap-2 text-[11px]">
                        <span className="truncate text-[var(--hm-text)] font-medium">{item.name || item.id}</span>
                        <div className="flex items-center gap-1 shrink-0 font-mono text-[10px] uppercase">
                          <StatusPill tone="info" className="text-[10px] font-mono px-1.5 py-0">
                            {item.protocol || 'tcp'}
                          </StatusPill>
                          <StatusPill tone="neutral" className="text-[10px] font-mono px-1.5 py-0">
                            {item.address_family || 'ipv4'}
                          </StatusPill>
                        </div>
                      </div>
                    ))}
                    {batchDeletePreview.overflowCount > 0 && (
                      <div className="px-3 py-1.5 text-[11px] text-[var(--hm-muted)] text-center tabular-nums">
                        …… 以及其余 {batchDeletePreview.overflowCount} 条目标
                      </div>
                    )}
                  </div>
                )}
              </div>
            }
          />
        </>
      )}

    </div>
  );
};
