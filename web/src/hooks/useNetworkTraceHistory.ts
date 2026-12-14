import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { apiFetch } from '../api';
import { chinaRound, mergeHistoryHead, needsEarlierRounds } from '../utils/networkTraceCalendar';
import type { NetTraceRecordItem, RouteHistory, TraceRound } from '../utils/networkTraceHistory';
import { useVisibilityRefresh } from './useVisibilityRefresh';

type HistoryKind = 'china' | 'global' | 'public';

async function fetchPage(kind: HistoryKind, path: string, signal: AbortSignal, cursor?: string): Promise<RouteHistory> {
  const url = kind === 'public' ? path : path + (cursor ? '&limit=100&cursor=' + encodeURIComponent(cursor) : '&limit=50');
  const options = { signal, cache: 'no-store' as const, skipAuthRedirect: kind === 'public' };
  if (kind === 'china') {
    const page = await apiFetch<Omit<RouteHistory, 'items'> & { items: NetTraceRecordItem[] }>(url, options);
    return { ...page, items: (page.items ?? []).map(chinaRound) };
  }
  const data = await apiFetch<RouteHistory>(url, options);
  if (kind === 'public') {
    // 不使用公开协议以外的游标、主机、标定、调度与操作权限。
    return { items: (data.items ?? []).map(({ collected_at, forward, reverse }): TraceRound => ({ collected_at, forward, reverse })) };
  }
  return { ...data, items: data.items ?? [] };
}

// 在同一条链路内只轮询首页。用户查看旧月份时按需翻页，额外跨过月初以比较边界处的路径。
export function useNetworkTraceHistory(kind: HistoryKind, path: string, throughMonth: string, onUnavailable?: () => void) {
  const [history, setHistory] = useState<RouteHistory | null>(null);
  const [error, setError] = useState('');
  const [pageError, setPageError] = useState('');
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(false);
  const [paging, setPaging] = useState(false);
  const [accepted, setAccepted] = useState(false);
  const keepArchive = useRef(false);
  keepArchive.current = !!throughMonth;
  const denied = useRef(onUnavailable);
  denied.current = onUnavailable;
  const refresh = useCallback(() => {
    setPageError('');
    setRevision(n => n + 1);
  }, []);
  const afterRun = () => {
    setAccepted(true);
    refresh();
  };
  useVisibilityRefresh(refresh, 0);
  const reject = useCallback((err: { status?: number }) => {
    if (err.status !== 403 && err.status !== 404) return false;
    setHistory(null);
    denied.current?.();
    return true;
  }, []);
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    let timer: number | undefined;
    let first = true;
    async function load() {
      if (signal.aborted || document.hidden) return;
      let poll = 15000;
      if (first) setLoading(true);
      try {
        const next = await fetchPage(kind, path, signal);
        if (signal.aborted) return;
        // 只在自动刷新时续接历史。主动刷新及标定后从新快照重新定位所选记录。
        if (first || kind === 'public') setHistory(next);
        else setHistory(prev => mergeHistoryHead(next, prev, keepArchive.current));
        setAccepted(false);
        first = false;
        setError('');
        if (next.running) poll = 2000;
      } catch (err: any) {
        if (signal.aborted) return;
        if (kind === 'public') setHistory(null);
        setError(kind === 'public' ? '公开路由暂不可用' : err.message || '读取路由失败');
        if (reject(err)) return;
      } finally {
        if (!signal.aborted) setLoading(false);
      }
      if (!signal.aborted) timer = window.setTimeout(load, poll);
    }
    void load();
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [path, kind, revision, reject]);

  const cursor = history?.next_cursor;
  const archiveRevision = history?.history_revision;
  const needMore = useMemo(() => !!cursor && needsEarlierRounds(history?.items ?? [], throughMonth),
    [cursor, history?.items, throughMonth]);
  useEffect(() => {
    if (!cursor || !needMore || pageError || loading) {
      setPaging(false);
      return;
    }
    const controller = new AbortController();
    const { signal } = controller;
    setPaging(true);
    fetchPage(kind, path, signal, cursor).then(page => {
      if (signal.aborted) return;
      if (page.next_cursor && (page.next_cursor === cursor || !page.items.length)) throw new Error('历史游标未前进');
      if (page.history_revision !== archiveRevision) {
        refresh();
        return;
      }
      setHistory(prev => prev?.next_cursor === cursor
        ? { ...prev, items: [...prev.items, ...page.items], next_cursor: page.next_cursor } : prev);
    }).catch(err => {
      if (signal.aborted) return;
      if (reject(err)) setError('无法访问该路由历史');
      else setPageError(err.message || '加载更早记录失败');
    });
    return () => controller.abort();
  }, [cursor, archiveRevision, needMore, kind, path, pageError, loading, reject, refresh]);

  return { history, error, pageError, loading, paging, accepted, afterRun, refresh, retryPage: () => setPageError('') };
}
