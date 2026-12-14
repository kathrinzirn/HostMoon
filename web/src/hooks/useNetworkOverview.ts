import { useCallback, useEffect, useMemo, useState } from 'react';
import { apiFetch, invalidateApiCache, REVALIDATE } from '../api';
import { alignRelativeTimeWindow, resolveTimeRange, type ResolvedTimeRange, type TimeRangeValue } from '../components/TimeRangePicker';
import type { ProbeSchedule } from '../components/network/ProbeSchedule';
import type { NetTraceRecordItem } from '../components/TraceRouteDrawer';
import type { BackboneTopologyData } from '../components/WorldGeoMap';
import { useQueuedRefresh } from './useQueuedRefresh';
import { useVisibilityRefresh } from './useVisibilityRefresh';

interface OverviewOptions {
  srcHostId: string;
  subTab: 'global' | 'china' | 'relay' | 'targets';
  proto: string;
  family: string;
  chinaProto: 'tcp' | 'icmp';
  setChinaProto: (proto: 'tcp' | 'icmp') => void;
  timeRange: TimeRangeValue;
  refreshSec: number;
  setErr: (message: string) => void;
}

function useNetworkWindow({ srcHostId, subTab, proto, family, timeRange, refreshSec }: OverviewOptions) {
  const [refreshTick, setRefreshTick] = useState(0);
  const advance = useCallback(() => setRefreshTick(n => n + 1), []);
  // 一轮刷新共用同一时间窗，避免拓扑、曲线与直方图跨越 15 秒边界。
  const resolvedWindow = useMemo(
    () => alignRelativeTimeWindow(resolveTimeRange(timeRange)),
    [timeRange, refreshTick, srcHostId, subTab, proto, family],
  );
  const rangeKey = JSON.stringify([timeRange.fromExpr, timeRange.toExpr]);
  const automatic = refreshSec > 0 && resolvedWindow.isRelative;
  useEffect(() => {
    if (!automatic) return;
    const timer = window.setInterval(() => { if (!document.hidden) advance(); }, refreshSec * 1000);
    return () => window.clearInterval(timer);
  }, [automatic, refreshSec, advance]);
  useVisibilityRefresh(advance, Math.max(2000, Math.round((refreshSec || 15) * 800)), automatic);
  return { refreshTick, resolvedWindow, rangeKey, advance };
}

function windowParams(win: ResolvedTimeRange) {
  return new URLSearchParams({ from_ms: String(win.fromMs), to_ms: String(win.toMs) });
}

async function fetchOverview(
  { srcHostId, subTab, proto, family }: OverviewOptions,
  chinaProto: string,
  win: ResolvedTimeRange,
  signal: AbortSignal,
) {
  const q = windowParams(win);
  if (srcHostId) q.set('source_host_id', srcHostId);
  if (subTab === 'china') {
    q.set('protocol', chinaProto);
  } else if (subTab !== 'global') {
    if (proto) q.set('protocol', proto);
    if (family) q.set('family', family);
  }
  const withSchedule = srcHostId && (subTab === 'targets' || subTab === 'china');
  const targetQuery = new URLSearchParams();
  if (srcHostId) targetQuery.set('source_host_id', srcHostId);
  if (withSchedule) targetQuery.set('include_schedule', '1');
  const [overview, result] = await Promise.all([
    apiFetch(`/api/v1/network/overview?${q}`, { ...REVALIDATE, signal }),
    apiFetch<any[] | { targets: any[]; schedule: ProbeSchedule }>(
      `/api/v1/network/targets?${targetQuery}`, withSchedule ? { ...REVALIDATE, signal } : { signal },
    ),
  ]);
  if (srcHostId && overview?.source_host_id !== srcHostId) {
    throw new Error('返回的观测源与当前选择不一致，请重新加载');
  }
  return {
    overview,
    targets: Array.isArray(result) ? result : result.targets,
    schedule: Array.isArray(result) ? undefined : result.schedule,
    loadedSrcHostId: srcHostId || overview?.source_host_id || '',
    loadedSubTab: subTab,
    chinaISPICMPEnabled: Boolean(overview?.china_isp_icmp_enabled),
    serverDefaultSourceId: String(overview?.default_source_host_id || '').trim(),
    serverDefaultLoaded: true,
  };
}

function useBackbone(enabled: boolean, rangeKey: string, tick: string, win: ResolvedTimeRange) {
  const [data, setData] = useState<BackboneTopologyData | null>(null);
  useQueuedRefresh(enabled ? rangeKey : null, tick, async signal => {
    try {
      const res = await apiFetch<BackboneTopologyData | null>(
        `/api/v1/network/backbone?${windowParams(win)}`, { ...REVALIDATE, signal },
      );
      if (!signal.aborted) setData(res && Array.isArray(res.nodes) ? res : null);
    } catch {
      // 无骨干数据时，地图仍可展示本地对等视图。
    }
  });
  return data;
}

const EMPTY_TRACES: Record<string, NetTraceRecordItem> = {};

function useNetworkTraces(sourceId: string, enabled: boolean, tick: number) {
  const [traces, setTraces] = useState({ sourceId: '', items: EMPTY_TRACES });
  const loadTraces = useQueuedRefresh(enabled && sourceId ? sourceId : null, tick, async signal => {
    try {
      const res = await apiFetch<{ items: NetTraceRecordItem[] }>(
        `/api/v1/network/traces?source_host_id=${encodeURIComponent(sourceId)}`, { ...REVALIDATE, signal },
      );
      if (signal.aborted) return;
      const items: Record<string, NetTraceRecordItem> = {};
      for (const item of res?.items || []) {
        if (item.source_host_id && item.source_host_id !== sourceId) continue;
        const key = `${item.family || 'ipv4'}|${(item.iata || '').toUpperCase()}|${item.isp || ''}`;
        items[key] = item;
      }
      setTraces({ sourceId, items });
    } catch {
      // 单次路由元数据读取失败时，保留该观测源的上一份标注。
    }
  });
  const awaitingTrace = traces.sourceId !== sourceId;
  return { traceMap: awaitingTrace ? EMPTY_TRACES : traces.items, awaitingTrace, loadTraces, setTraces };
}

/** 总览、骨干图和路由标注分别排队，避免慢查询阻塞其余视图。 */
export function useNetworkOverview(options: OverviewOptions) {
  const { srcHostId, subTab, proto, family, chinaProto, setChinaProto, setErr } = options;
  const { refreshTick, resolvedWindow, rangeKey, advance } = useNetworkWindow(options);
  const [data, setData] = useState<Awaited<ReturnType<typeof fetchOverview>>>({
    overview: null, targets: [], schedule: undefined, loadedSrcHostId: '', loadedSubTab: subTab,
    chinaISPICMPEnabled: false, serverDefaultSourceId: '', serverDefaultLoaded: false,
  });
  const [overviewLoading, setOverviewLoading] = useState(true);
  const [overviewLoaded, setOverviewLoaded] = useState(false);
  const [overviewActiveRefresh, setOverviewActiveRefresh] = useState(false);
  const effectiveChinaProto = data.chinaISPICMPEnabled ? chinaProto : 'tcp';
  const query = JSON.stringify([srcHostId, subTab, effectiveChinaProto, proto, family, rangeKey]);
  const tick = JSON.stringify([resolvedWindow.fromMs, resolvedWindow.toMs, refreshTick]);
  useEffect(() => { setOverviewActiveRefresh(true); }, [query]);
  useQueuedRefresh(query, tick, async signal => {
    setOverviewLoading(true);
    setErr('');
    try {
      const next = await fetchOverview(options, effectiveChinaProto, resolvedWindow, signal);
      if (signal.aborted) return;
      setData(next);
      if (!next.chinaISPICMPEnabled) setChinaProto('tcp');
    } catch (error) {
      if (!signal.aborted) setErr(error instanceof Error ? error.message : '加载网络拓扑数据失败');
    } finally {
      if (!signal.aborted) {
        setOverviewLoaded(true);
        setOverviewLoading(false);
        setOverviewActiveRefresh(false);
      }
    }
  });

  const backboneData = useBackbone(subTab === 'global', rangeKey, tick, resolvedWindow);
  const traces = useNetworkTraces(srcHostId, subTab === 'china', refreshTick);
  const triggerManualOverviewRefresh = useCallback(() => {
    invalidateApiCache('/api/v1/network/series');
    setOverviewActiveRefresh(true);
    advance();
  }, [advance]);
  const clearOverview = () => setData(prev => ({ ...prev, overview: null, loadedSrcHostId: '' }));
  return {
    ...data, ...traces, backboneData, refreshTick, resolvedWindow, rangeKey, effectiveChinaProto,
    overviewLoading, overviewLoaded, overviewActiveRefresh, triggerManualOverviewRefresh, clearOverview, advance,
  };
}
