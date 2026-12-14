import { useCallback, useEffect, useRef, useState } from 'react';
import { apiFetch, REVALIDATE } from '../api';

export type IncidentFilter = 'all' | 'firing' | 'resolved';

interface Incident {
  id: string;
  state: 'firing' | 'pending' | 'resolved' | 'notified';
  rule_id: string;
  rule_name: string;
  version: number;
  host_id?: string;
  host_name?: string;
  summary: string;
  context_json?: string;
  started_at: string;
  ack_by?: string;
  ack_at?: string;
  resolved_at?: string;
}

interface IncidentPage {
  items: Incident[];
  total: number;
  all_count: number;
  firing: number;
  pending: number;
  resolved: number;
  unacked_firing: number;
  next_cursor?: string;
}

interface PageRequest {
  filter: IncidentFilter;
  cursors: string[];
}

/** 翻页只保留游标栈。筛选、总量和行数据随同一次响应提交，失败时保留上次成功页。 */
export function useIncidentPages(initial: IncidentFilter) {
  const [page, setPage] = useState<(IncidentPage & PageRequest) | null>(null);
  const position = useRef<PageRequest>({ filter: initial, cursors: [''] });
  const controller = useRef<AbortController | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => () => controller.current?.abort(), []);

  const load = useCallback(async (request: PageRequest = position.current) => {
    controller.current?.abort();
    const current = new AbortController();
    controller.current = current;
    const { filter, cursors } = request;
    const params = new URLSearchParams({ paged: 'true', limit: '100' });
    if (filter !== 'all') params.set('state', filter);
    const cursor = cursors.at(-1);
    if (cursor) params.set('cursor', cursor);
    setLoading(true);
    setError('');
    try {
      const data = await apiFetch<IncidentPage>(`/api/v1/alerts/incidents?${params}`, {
        ...REVALIDATE,
        signal: current.signal,
      });
      if (current.signal.aborted) return;
      if (!data || !Number.isFinite(data.all_count)) throw new Error('告警事件分页数据不完整');
      position.current = request;
      setPage({ ...data, items: data.items ?? [], ...request });
    } catch (e) {
      if (!current.signal.aborted) setError(e instanceof Error ? e.message : '告警事件加载失败');
    } finally {
      if (!current.signal.aborted) setLoading(false);
    }
  }, []);

  const first = useCallback((filter: IncidentFilter) => load({ filter, cursors: [''] }), [load]);
  const previous = () => {
    if (page && page.cursors.length > 1) return load({ filter: page.filter, cursors: page.cursors.slice(0, -1) });
  };
  const next = () => {
    if (page?.next_cursor) return load({ filter: page.filter, cursors: [...page.cursors, page.next_cursor] });
  };
  return { page, loading, error, first, previous, next, reload: load };
}
