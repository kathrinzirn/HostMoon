import { useEffect, useRef } from 'react';

/**
 * 标签页切回可见时的节流刷新 Hook：
 * - 防止多页面/多组件在 visibilitychange 时无节流惊群全量重拉
 * - 使用 ref 持有最新回调，避免因函数引用变化频繁解绑/重绑事件监听
 * - 仅当 document.visibilityState === 'visible' 且距上次触发 >= minIntervalMs 时执行
 */
export function useVisibilityRefresh(
  onRefresh: () => void,
  minIntervalMs: number,
  enabled = true,
): void {
  const onRefreshRef = useRef(onRefresh);
  onRefreshRef.current = onRefresh;
  const lastRunRef = useRef<number>(Date.now());

  useEffect(() => {
    if (!enabled || typeof document === 'undefined') return;
    const handleVisibilityChange = () => {
      if (document.visibilityState !== 'visible') return;
      const now = Date.now();
      const minGap = Number.isFinite(minIntervalMs) ? Math.max(0, minIntervalMs) : 0;
      if (now - lastRunRef.current < minGap) return;
      lastRunRef.current = now;
      onRefreshRef.current();
    };
    document.addEventListener('visibilitychange', handleVisibilityChange);
    return () => {
      document.removeEventListener('visibilitychange', handleVisibilityChange);
    };
  }, [enabled, minIntervalMs]);
}
