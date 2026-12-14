import { useEffect, useState } from 'react';

function getInitialMatch(query: string, defaultValue: boolean): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
    return defaultValue;
  }
  try {
    return window.matchMedia(query).matches;
  } catch {
    return defaultValue;
  }
}

/**
 * 响应式媒体查询 Hook（首帧同步读取，避免闪烁；兼容旧版 Safari addListener）
 */
export function useMediaQuery(query: string, defaultValue = false): boolean {
  const [matches, setMatches] = useState<boolean>(() => getInitialMatch(query, defaultValue));

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
      return;
    }
    const mql = window.matchMedia(query);
    setMatches(mql.matches);

    const onChange = (event: MediaQueryListEvent) => {
      setMatches(event.matches);
    };

    if (typeof mql.addEventListener === 'function') {
      mql.addEventListener('change', onChange);
      return () => mql.removeEventListener('change', onChange);
    }
    // 兼容旧版 Safari
    mql.addListener(onChange);
    return () => mql.removeListener(onChange);
  }, [query]);

  return matches;
}

/** 手机端主断点：<768px */
export function useIsMobile(): boolean {
  return useMediaQuery('(max-width: 767px)');
}

/** 矮横屏触控视口（如手机横置）：高度 ≤500px 且横向且粗指针，避免 PC 矮窗/DevTools 误触发 */
export function useIsShortLandscape(): boolean {
  return useMediaQuery('(max-height: 500px) and (orientation: landscape) and (pointer: coarse)');
}

/** 粗指针触控设备（手机 / 平板） */
export function useCoarsePointer(): boolean {
  return useMediaQuery('(pointer: coarse)');
}
