import { useEffect, useMemo, useRef, useState } from 'react';
import {
  fetchNetworkSeriesBatch,
  fetchPublicNetworkSeriesBatch,
  parseNetworkSeriesResponse,
  type NetworkSeriesBatchItem,
  type NetworkSeriesMetaRecord,
  type PublicNetworkSeriesBatchItem,
} from '../api';
import { LiveSeriesHistory } from '../utils/liveSeriesHistory';
import { useQueuedRefresh } from './useQueuedRefresh';

type SeriesWindow = { fromMs: number; toMs: number };
type Target<T> = Omit<T, 'key' | 'from_ms' | 'to_ms' | 'max_points'> & { key: string };
export type AdminSeriesTarget = Target<NetworkSeriesBatchItem>;
export type PublicSeriesTarget = Target<PublicNetworkSeriesBatchItem>;
type SeriesOptions = {
  enabled: boolean;
  rangeKey: string;
  maintainHistory?: boolean;
} & (
  | { scope: 'admin'; targets: AdminSeriesTarget[]; window: SeriesWindow; refreshTick: number }
  | { scope: 'public'; targets: PublicSeriesTarget[]; window: SeriesWindow | null; hours: number }
);

type SeriesTarget = AdminSeriesTarget | PublicSeriesTarget;

interface Snapshot<T> {
  query: string;
  identities: Map<string, string>;
  rangeKey: string;
  windowKey: string;
  window: SeriesWindow;
  samples: Record<string, T[]>;
  meta: Record<string, NetworkSeriesMetaRecord>;
  withMeta: Set<string>;
}

const BUCKET_MS = 15_000;
const EMPTY = {};

function relativeWindow(hours: number): SeriesWindow {
  const toMs = Math.floor(Date.now() / BUCKET_MS) * BUCKET_MS;
  return { fromMs: toMs - hours * 3_600_000, toMs };
}

// 同一曲线被固定、比较和直方图同时引用时，只发一次最完整的查询。
// 显示顺序变化不会打断请求，复用同一个 key 指向新目标时不能沿用旧样本。
function planSeries(targets: SeriesTarget[]) {
  const unique = new Map<string, SeriesTarget>();
  for (const item of targets) {
    if (!unique.has(item.key) || item.include_meta) unique.set(item.key, item);
  }
  const identities = new Map<string, string>();
  const signature: string[] = [];
  for (const item of unique.values()) {
    const source = 'target_id' in item
      ? [item.source_host_id, item.target_id, item.route_mode]
      : [item.source_public_id, item.public_target_id];
    const id = JSON.stringify([item.key, source, item.protocol, item.family]);
    identities.set(item.key, id);
    signature.push(id + (item.include_meta ? ':meta' : ''));
  }
  return { unique, identities, signature: signature.sort() };
}

function prepareBatch<T>(plan: ReturnType<typeof planSeries>, previous: Snapshot<T> | null, next: Snapshot<T>) {
  const missing: SeriesTarget[] = [];
  for (const [key, item] of plan.unique) {
    if (previous && previous.identities.get(key) === plan.identities.get(key)
      && Object.hasOwn(previous.samples, key) && (!item.include_meta || previous.withMeta.has(key))) {
      next.samples[key] = previous.samples[key];
      if (previous.meta[key]) next.meta[key] = previous.meta[key];
      if (previous.withMeta.has(key)) next.withMeta.add(key);
    } else {
      missing.push(item);
    }
  }
  return missing;
}

export function useNetworkSeries<T extends { ts_ms: number } = any>(options: SeriesOptions) {
  const { targets, scope, rangeKey, maintainHistory, enabled } = options;
  const refreshTick = scope === 'admin' ? options.refreshTick : 0;
  const hours = scope === 'public' ? options.hours : 0;
  const maxPoints = scope === 'public' ? 600 : 1500;
  const rolling = scope === 'public' && !options.window;
  const plan = useMemo(() => planSeries(targets), [targets]);
  const query = enabled && plan.unique.size
    ? JSON.stringify([scope, rangeKey, rolling, hours, maintainHistory, plan.signature]) : null;
  const tick = JSON.stringify([options.window?.fromMs, options.window?.toMs, refreshTick]);
  const history = useRef<LiveSeriesHistory<T> | null>(null);
  const committed = useRef<Snapshot<T> | null>(null);
  const [snapshot, setSnapshot] = useState<Snapshot<T> | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (query !== null) return;
    committed.current = null;
    history.current = null;
    setSnapshot(null);
    setError('');
    setLoading(false);
  }, [query]);

  const refresh = useQueuedRefresh(query, tick, async signal => {
    if (!query || (rolling && document.hidden)) return;
    const window = options.window ?? relativeWindow(hours);
    const windowKey = `${window.fromMs}:${window.toMs}:${refreshTick}`;
    const previous = committed.current;
    const same = previous?.rangeKey === rangeKey && previous.windowKey === windowKey;
    const next: Snapshot<T> = {
      query, identities: plan.identities, rangeKey, windowKey, window, samples: {}, meta: {}, withMeta: new Set(),
    };
    const missing = prepareBatch(plan, same ? previous : null, next);
    if (maintainHistory) {
      history.current ??= new LiveSeriesHistory<T>();
      history.current.retain(new Set(plan.identities.values()));
    } else {
      history.current = null;
    }
    setError('');
    try {
      if (missing.length) {
        setLoading(true);
        const bounds = { from_ms: window.fromMs, to_ms: window.toMs, max_points: maxPoints };
        const results = scope === 'admin'
          ? await fetchNetworkSeriesBatch<unknown>(missing.map(item => ({ ...item as AdminSeriesTarget, ...bounds })), signal)
          : await fetchPublicNetworkSeriesBatch<unknown>(missing.map(item => ({ ...item as PublicSeriesTarget, ...bounds })), signal);
        if (signal.aborted) return;
        let failed = 0;
        for (const item of missing) {
          const raw = results[item.key];
          if (!raw || typeof raw !== 'object' || 'error' in raw) {
            failed++;
            continue;
          }
          const { samples, meta } = parseNetworkSeriesResponse(raw);
          next.samples[item.key] = history.current
            ? history.current.merge(plan.identities.get(item.key)!, rangeKey, window.fromMs, window.toMs, samples, maxPoints)
            : samples;
          if (item.include_meta) next.withMeta.add(item.key);
          if (meta) next.meta[item.key] = meta;
        }
        if (failed) {
          setError(`${failed} 条曲线未能更新`);
          if (!Object.keys(next.samples).length) return;
        }
      }
      committed.current = next;
      setSnapshot(next);
    } catch (e) {
      if (!signal.aborted) setError(scope === 'admin' && e instanceof Error ? e.message : '趋势数据更新失败');
    } finally {
      if (!signal.aborted) setLoading(false);
    }
  });

  useEffect(() => {
    if (!query || !rolling) return;
    const poll = () => { if (!document.hidden) refresh(); };
    const timer = window.setInterval(poll, BUCKET_MS);
    document.addEventListener('visibilitychange', poll);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', poll);
    };
  }, [query, rolling, refresh]);

  const visible = snapshot?.query === query ? snapshot : null;
  return {
    samples: visible?.samples ?? (EMPTY as Record<string, T[]>),
    meta: visible?.meta ?? (EMPTY as Record<string, NetworkSeriesMetaRecord>),
    window: visible?.window ?? options.window ?? relativeWindow(hours),
    loading,
    error,
    hasLoadedOnce: !!visible,
  };
}
