import { useEffect } from 'react';

interface SavedBodyStyles {
  position: string;
  top: string;
  left: string;
  right: string;
  width: string;
  overflow: string;
  paddingRight: string;
  overscrollBehaviorY: string;
}

let lockCount = 0;
let savedScrollY = 0;
let savedStyles: SavedBodyStyles | null = null;

function restoreScrollPosition(y: number): void {
  try {
    window.scrollTo({ top: y, left: 0, behavior: 'instant' as ScrollBehavior });
  } catch {
    window.scrollTo(0, y);
  }
}

/**
 * 引用计数式页面滚动锁（iOS Safari position:fixed 方案 + 解锁精确恢复 scrollY）
 * 支持多个嵌套 Sheet / Modal 并发加锁与任意顺序释放。
 */
export function acquireBodyScrollLock(): void {
  if (typeof window === 'undefined' || typeof document === 'undefined') return;
  lockCount += 1;
  if (lockCount > 1) return;

  const body = document.body;
  const docEl = document.documentElement;
  savedScrollY = window.scrollY || window.pageYOffset || docEl.scrollTop || 0;
  const scrollbarGap = Math.max(0, window.innerWidth - docEl.clientWidth);

  savedStyles = {
    position: body.style.position,
    top: body.style.top,
    left: body.style.left,
    right: body.style.right,
    width: body.style.width,
    overflow: body.style.overflow,
    paddingRight: body.style.paddingRight,
    overscrollBehaviorY: docEl.style.overscrollBehaviorY,
  };

  body.style.position = 'fixed';
  body.style.top = `-${savedScrollY}px`;
  body.style.left = '0';
  body.style.right = '0';
  body.style.width = '100%';
  body.style.overflow = 'hidden';
  if (scrollbarGap > 0) {
    body.style.paddingRight = `${scrollbarGap}px`;
  }
  docEl.style.overscrollBehaviorY = 'none';
}

export function releaseBodyScrollLock(): void {
  if (typeof window === 'undefined' || typeof document === 'undefined') return;
  if (lockCount === 0) return;
  lockCount -= 1;
  if (lockCount > 0 || !savedStyles) return;

  const body = document.body;
  const docEl = document.documentElement;
  const styles = savedStyles;
  const targetY = savedScrollY;
  savedStyles = null;

  body.style.position = styles.position;
  body.style.top = styles.top;
  body.style.left = styles.left;
  body.style.right = styles.right;
  body.style.width = styles.width;
  body.style.overflow = styles.overflow;
  body.style.paddingRight = styles.paddingRight;
  docEl.style.overscrollBehaviorY = styles.overscrollBehaviorY;

  restoreScrollPosition(targetY);
}

export function useBodyScrollLock(locked: boolean): void {
  useEffect(() => {
    if (!locked) return;
    acquireBodyScrollLock();
    return () => {
      releaseBodyScrollLock();
    };
  }, [locked]);
}
