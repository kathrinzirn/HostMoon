import { useCallback, useEffect, useRef } from 'react';

/**
 * 同一查询只保留一个在途请求和一次补刷，补刷读取最近一次已渲染的时间窗。
 * 参数换组或卸载时，取消旧请求并丢弃它排队的刷新。调用方在提交数据前检查 signal。
 */
export function useQueuedRefresh(
  query: string | null,
  tick: number | string,
  load: (signal: AbortSignal) => Promise<void>,
) {
  const latest = useRef(load);
  const refresh = useRef<(() => void) | null>(null);
  useEffect(() => { latest.current = load; });

  useEffect(() => {
    if (query === null) return;
    let active: AbortController | null = null;
    let queued = false;

    const request = () => {
      if (active) {
        queued = true;
        return;
      }
      const controller = new AbortController();
      active = controller;
      void latest.current(controller.signal).finally(() => {
        active = null;
        if (queued && !controller.signal.aborted) {
          queued = false;
          request();
        }
      });
    };
    refresh.current = request;
    return () => {
      refresh.current = null;
      active?.abort();
    };
  }, [query]);

  useEffect(() => { refresh.current?.(); }, [query, tick]);
  return useCallback(() => refresh.current?.(), []);
}
