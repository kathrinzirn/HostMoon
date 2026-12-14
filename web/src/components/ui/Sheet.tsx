import React, { useCallback, useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { X } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { useIsMobile, useIsShortLandscape } from '../../hooks/useMediaQuery';
import { useBodyScrollLock } from '../../hooks/useBodyScrollLock';
import { useVisualViewport } from '../../hooks/useVisualViewport';

/* ============================================================================
 * 全局嵌套浮层栈 + history.pushState 安全返回管理（供 Sheet 与 ChartFullscreenModal 共享）
 * ============================================================================ */

interface OverlayEntry {
  id: string;
  onClose: () => void;
  dismissible: boolean;
  useHistory: boolean;
  isFullscreen: boolean;
  historyPushed: boolean;
  closedByPopstate: boolean;
}

const overlayStack: OverlayEntry[] = [];
const knownPushedIds = new Set<string>();
const pendingBackIds = new Set<string>();
const pendingPushQueue: OverlayEntry[] = [];
const fsListeners = new Set<() => void>();
let overlaySeq = 0;
let suppressSelfPopstate = 0;
let popstateAttached = false;
let flushBackScheduled = false;

function readHistorySheetId(): string | undefined {
  if (typeof window === 'undefined') return undefined;
  const st = window.history.state;
  if (st && typeof st === 'object' && '__hmSheetId' in st) {
    const raw = (st as Record<string, unknown>).__hmSheetId;
    return typeof raw === 'string' ? raw : undefined;
  }
  return undefined;
}

function buildNextHistoryState(sheetId: string): Record<string, unknown> {
  const cur = typeof window !== 'undefined' ? window.history.state : null;
  if (cur && typeof cur === 'object' && !Array.isArray(cur)) {
    return { ...(cur as Record<string, unknown>), __hmSheetId: sheetId };
  }
  return { __hmSheetId: sheetId };
}

function notifyFullscreenChange(): void {
  fsListeners.forEach((fn) => {
    try {
      fn();
    } catch {
      // ignore listener errors
    }
  });
}

function getHasFullscreenOverlay(): boolean {
  return overlayStack.some((item) => item.isFullscreen);
}

function isTopOverlay(id: string): boolean {
  return overlayStack.length > 0 && overlayStack[overlayStack.length - 1].id === id;
}

export function hasOpenTopLayerGlassOverlay(panel?: HTMLElement | null): boolean {
  if (typeof document === 'undefined') return false;
  if (document.querySelector('[data-glass-popup][data-open]')) return true;
  // 检测由 UI SDK GlassDialog / AlertDialog 打开的外部 Top-Layer 对话框
  const dialogs = document.querySelectorAll<HTMLElement>(
    'dialog[open], [role="alertdialog"][data-open], [role="dialog"][data-open][data-glass-host], [role="dialog"][data-glass-skip]'
  );
  for (const d of dialogs) {
    if (!panel || (!panel.contains(d) && d !== panel)) return true;
  }
  return false;
}

function pushEntryHistory(entry: OverlayEntry): void {
  if (typeof window === 'undefined' || !entry.useHistory || entry.historyPushed) return;
  if (!overlayStack.includes(entry)) return;
  ensurePopstateListener();
  knownPushedIds.add(entry.id);
  try {
    const curId = readHistorySheetId();
    if (curId && pendingBackIds.has(curId)) {
      pendingBackIds.delete(curId);
      window.history.replaceState(buildNextHistoryState(entry.id), '');
    } else {
      window.history.pushState(buildNextHistoryState(entry.id), '');
    }
    entry.historyPushed = true;
  } catch {
    // 沙盒/受限环境忽略 pushState 异常
  }
}

function flushPendingPushQueue(): void {
  if (suppressSelfPopstate > 0 || pendingPushQueue.length === 0) return;
  const queued = pendingPushQueue.splice(0, pendingPushQueue.length);
  for (const item of queued) {
    if (overlayStack.includes(item) && !item.historyPushed) {
      pushEntryHistory(item);
    }
  }
}

function handleGlobalPopstate(): void {
  const curId = readHistorySheetId();

  if (suppressSelfPopstate > 0) {
    suppressSelfPopstate -= 1;
    if (
      curId &&
      knownPushedIds.has(curId) &&
      !overlayStack.some((item) => item.id === curId)
    ) {
      suppressSelfPopstate += 1;
      window.history.back();
      return;
    }
    if (suppressSelfPopstate === 0) {
      flushPendingPushQueue();
    }
    return;
  }

  const top = overlayStack[overlayStack.length - 1];
  if (!top || !top.useHistory || !top.historyPushed) return;
  if (curId === top.id) return;

  if (!top.dismissible) {
    try {
      window.history.pushState(buildNextHistoryState(top.id), '');
    } catch {
      // ignore history errors
    }
    return;
  }

  top.closedByPopstate = true;
  const idx = overlayStack.lastIndexOf(top);
  if (idx >= 0) {
    overlayStack.splice(idx, 1);
  }
  notifyFullscreenChange();
  top.onClose();
}

function ensurePopstateListener(): void {
  if (popstateAttached || typeof window === 'undefined') return;
  window.addEventListener('popstate', handleGlobalPopstate);
  popstateAttached = true;
}

function registerOverlay(entry: OverlayEntry): number {
  overlayStack.push(entry);
  if (entry.useHistory && typeof window !== 'undefined') {
    ensurePopstateListener();
    const curId = readHistorySheetId();
    if (curId && pendingBackIds.has(curId)) {
      pushEntryHistory(entry);
    } else if (suppressSelfPopstate > 0) {
      pendingPushQueue.push(entry);
    } else {
      pushEntryHistory(entry);
    }
  }
  if (entry.isFullscreen) {
    notifyFullscreenChange();
  }
  return overlayStack.length - 1;
}

function unregisterOverlay(entry: OverlayEntry): void {
  const idx = overlayStack.lastIndexOf(entry);
  if (idx >= 0) {
    overlayStack.splice(idx, 1);
  }
  const qIdx = pendingPushQueue.lastIndexOf(entry);
  if (qIdx >= 0) {
    pendingPushQueue.splice(qIdx, 1);
  }
  if (entry.isFullscreen) {
    notifyFullscreenChange();
  }

  if (!entry.useHistory || !entry.historyPushed || entry.closedByPopstate || typeof window === 'undefined') {
    return;
  }

  pendingBackIds.add(entry.id);
  if (!flushBackScheduled) {
    flushBackScheduled = true;
    Promise.resolve().then(() => {
      flushBackScheduled = false;
      const curId = readHistorySheetId();
      if (
        curId &&
        pendingBackIds.has(curId) &&
        !overlayStack.some((item) => item.id === curId)
      ) {
        suppressSelfPopstate += 1;
        window.history.back();
      }
      pendingBackIds.clear();
    });
  }
}

export interface OverlayStackOptions {
  open: boolean;
  onClose: () => void;
  dismissible?: boolean;
  useHistory?: boolean;
  isFullscreen?: boolean;
  baseZIndex?: number;
}

/**
 * 通用浮层栈 Hook：为 Sheet / ChartFullscreenModal 统一提供嵌套 z-index、栈顶 Esc / ⌘. 关闭、
 * 嵌套 history.pushState 返回拦截以及全屏状态广播。
 */
export function useOverlayStackEntry({
  open,
  onClose,
  dismissible = true,
  useHistory = false,
  isFullscreen = false,
  baseZIndex = 70,
}: OverlayStackOptions): { zIndex: number; isTop: () => boolean } {
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const dismissibleRef = useRef(dismissible);
  dismissibleRef.current = dismissible;
  const entryRef = useRef<OverlayEntry | null>(null);

  const [depth, setDepth] = useState(0);

  useEffect(() => {
    if (!open) return;

    const id = `hm-sheet-${++overlaySeq}`;
    const entry: OverlayEntry = {
      id,
      onClose: () => onCloseRef.current(),
      dismissible: dismissibleRef.current,
      useHistory,
      isFullscreen,
      historyPushed: false,
      closedByPopstate: false,
    };
    entryRef.current = entry;

    const stackIndex = registerOverlay(entry);
    setDepth(stackIndex);

    const onKeyDown = (e: KeyboardEvent) => {
      const isCancel = e.key === 'Escape' || (e.metaKey && e.key === '.');
      if (!isCancel || e.defaultPrevented) return;
      if (!dismissibleRef.current) return;
      if (!isTopOverlay(id)) return;
      // 若当前有 Top-Layer Liquid Glass Popover/Select/Menu/Dialog 打开，优先让其自身消费 Esc
      if (hasOpenTopLayerGlassOverlay()) return;
      e.preventDefault();
      onCloseRef.current();
    };
    window.addEventListener('keydown', onKeyDown);

    return () => {
      window.removeEventListener('keydown', onKeyDown);
      if (entryRef.current === entry) {
        entryRef.current = null;
      }
      unregisterOverlay(entry);
    };
  }, [open, useHistory, isFullscreen]);

  useEffect(() => {
    if (entryRef.current) {
      entryRef.current.dismissible = dismissible;
    }
  }, [dismissible]);

  const isTop = useCallback(() => {
    const cur = entryRef.current;
    return cur ? isTopOverlay(cur.id) : false;
  }, []);

  return { zIndex: baseZIndex + depth * 2, isTop };
}

export function useHasFullscreenOverlay(): boolean {
  const [hasFs, setHasFs] = useState<boolean>(() => getHasFullscreenOverlay());

  useEffect(() => {
    const sync = () => setHasFs(getHasFullscreenOverlay());
    sync();
    fsListeners.add(sync);
    return () => {
      fsListeners.delete(sync);
    };
  }, []);

  return hasFs;
}

/* ============================================================================
 * 统一 <Sheet> 浮层原语组件（Apple HIG × Liquid Glass 同心圆角与毛玻璃材质）
 * ============================================================================ */

export interface SheetProps {
  open: boolean;
  onClose: () => void;
  title?: React.ReactNode;
  subtitle?: React.ReactNode;
  /** 移动端形态：auto = 圆角底部弹层（≤85dvh，支持下滑关闭）；full = iOS 式全屏页（h-dvh） */
  variant?: 'auto' | 'full';
  /** 桌面端形态：dialog = 居中磨砂模态框；drawer-right = macOS Tahoe 浮动右侧抽屉；none = 桌面不渲染 */
  desktop?: 'dialog' | 'drawer-right' | 'none';
  /** 桌面端面板最大宽度 Tailwind 类 */
  desktopMaxWidth?: string;
  /** 标题栏右侧操作槽位 */
  headerActions?: React.ReactNode;
  /** 底部吸底操作槽位 */
  footer?: React.ReactNode;
  /** 是否允许点击遮罩 / Esc / ⌘. / 下滑手柄 / 系统返回关闭，默认 true */
  dismissible?: boolean;
  /** 是否允许点击遮罩空白处关闭（仍要求按下与抬起均落在遮罩自身），默认 true */
  closeOnBackdrop?: boolean;
  className?: string;
  bodyClassName?: string;
  zIndex?: number;
  hideHeader?: boolean;
  closeLabel?: React.ReactNode;
  closeOnHistoryBack?: boolean;
  children: React.ReactNode;
}

const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

export const Sheet: React.FC<SheetProps> = (props) => {
  if (!props.open) return null;
  return <SheetImpl {...props} />;
};

const SheetImpl: React.FC<SheetProps> = ({
  open,
  onClose,
  title,
  subtitle,
  variant = 'auto',
  desktop = 'dialog',
  desktopMaxWidth,
  headerActions,
  footer,
  dismissible = true,
  closeOnBackdrop = true,
  className = '',
  bodyClassName = '',
  zIndex,
  hideHeader = false,
  closeLabel,
  closeOnHistoryBack,
  children,
}) => {
  const isMobile = useIsMobile();
  const isShortLandscape = useIsShortLandscape();
  const isMobileSheet = isMobile || isShortLandscape;
  const shouldRender = open && (isMobileSheet || desktop !== 'none');

  const vv = useVisualViewport();
  const panelRef = useRef<HTMLDivElement>(null);
  const titleId = React.useId();
  const backdropPointerDownRef = useRef(false);

  const [dragY, setDragY] = useState(0);
  const [dragging, setDragging] = useState(false);
  const dragStateRef = useRef<{
    pointerId: number;
    startY: number;
    startTime: number;
    lastY: number;
  } | null>(null);

  const enableHistory = closeOnHistoryBack ?? isMobileSheet;
  const isFullscreenSheet = isMobileSheet && variant === 'full';

  const { zIndex: resolvedZIndex, isTop } = useOverlayStackEntry({
    open: shouldRender,
    onClose,
    dismissible,
    useHistory: enableHistory,
    isFullscreen: isFullscreenSheet,
    baseZIndex: zIndex ?? 70,
  });

  useBodyScrollLock(shouldRender);

  useEffect(() => {
    if (!shouldRender || typeof document === 'undefined') return;
    const prevFocused = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const panel = panelRef.current;

    const timer = window.setTimeout(() => {
      if (!panel) return;
      const explicitAuto = panel.querySelector<HTMLElement>('[data-autofocus="true"]');
      if (explicitAuto) {
        explicitAuto.focus({ preventScroll: true });
      } else if (!panel.contains(document.activeElement)) {
        panel.focus({ preventScroll: true });
      }
    }, 0);

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Tab' || !panel) return;
      // 仅最顶层 Sheet 管理焦点陷阱，避免嵌套 Sheet 互相争抢 Tab 焦点
      if (!isTop()) return;
      // 放行位于 Top-Layer Liquid Glass Popover / Select / Menu / GlassDialog 内部的焦点漫游
      if (hasOpenTopLayerGlassOverlay(panel)) return;
      const activeEl = document.activeElement;
      if (
        activeEl instanceof HTMLElement &&
        (activeEl.closest('[data-glass-popup]') ||
          activeEl.closest('dialog[open]') ||
          activeEl.closest('[role="alertdialog"]'))
      ) {
        return;
      }
      const focusables = Array.from(panel.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
        (el) => el.offsetParent !== null
      );
      if (focusables.length === 0) {
        e.preventDefault();
        panel.focus();
        return;
      }
      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      if (e.shiftKey) {
        if (
          document.activeElement === first ||
          document.activeElement === panel ||
          !panel.contains(document.activeElement)
        ) {
          e.preventDefault();
          last.focus();
        }
      } else if (
        document.activeElement === last ||
        document.activeElement === panel ||
        !panel.contains(document.activeElement)
      ) {
        e.preventDefault();
        first.focus();
      }
    };

    document.addEventListener('keydown', onKeyDown);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener('keydown', onKeyDown);
      // 触屏上只恢复按钮焦点，避免重新聚焦输入框唤起软键盘。
      if (prevFocused?.isConnected && (!isMobileSheet || prevFocused.tagName === 'BUTTON')) {
        try {
          prevFocused.focus({ preventScroll: true });
        } catch {
          // ignore
        }
      }
    };
  }, [shouldRender, isMobileSheet]);

  const handleDragStart = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      if (!dismissible || !isMobileSheet || variant !== 'auto' || dragStateRef.current || !e.isPrimary) return;
      if (e.button !== 0 && e.pointerType === 'mouse') return;
      const target = e.target as HTMLElement | null;
      if (target && target.closest('button, a, input, select, textarea, [data-no-sheet-drag="true"]')) {
        return;
      }
      dragStateRef.current = {
        pointerId: e.pointerId,
        startY: e.clientY,
        startTime: performance.now(),
        lastY: e.clientY,
      };
      setDragging(true);
      try {
        e.currentTarget.setPointerCapture(e.pointerId);
      } catch {
        // ignore capture error
      }
    },
    [dismissible, isMobileSheet, variant]
  );

  const handleDragMove = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    const st = dragStateRef.current;
    if (!st || st.pointerId !== e.pointerId) return;
    const dy = Math.max(0, e.clientY - st.startY);
    st.lastY = e.clientY;
    setDragY(dy);
  }, []);

  const handleDragEnd = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      const st = dragStateRef.current;
      if (!st || st.pointerId !== e.pointerId) return;
      const dy = Math.max(0, st.lastY - st.startY);
      const dt = Math.max(1, performance.now() - st.startTime);
      const velocity = dy / dt;
      dragStateRef.current = null;
      setDragging(false);

      setDragY(0);
      // 系统取消手势或丢失指针捕获时只回弹，不丢弃未提交的输入。
      if (e.type === 'pointerup' && (dy > 96 || (dy > 32 && velocity > 0.45))) onClose();
    },
    [onClose]
  );

  if (!shouldRender || typeof document === 'undefined') {
    return null;
  }

  const handleBackdropPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    backdropPointerDownRef.current =
      e.target === e.currentTarget && (e.pointerType !== 'mouse' || e.button === 0);
  };

  const handleBackdropPointerCancel = () => {
    backdropPointerDownRef.current = false;
  };

  // 仅当按下与抬起均直接落在遮罩层自身时才关闭，避免弹窗内拖选文本滑出边界松手误关
  const handleBackdropClick = (e: React.MouseEvent<HTMLDivElement>) => {
    const startedOnBackdrop = backdropPointerDownRef.current;
    backdropPointerDownRef.current = false;
    if (
      startedOnBackdrop &&
      e.target === e.currentTarget &&
      dismissible &&
      closeOnBackdrop &&
      !hasOpenTopLayerGlassOverlay(panelRef.current)
    ) {
      onClose();
    }
  };

  /* 分支 1：移动端全屏 Sheet（iOS 26 风格页） */
  if (isMobileSheet && variant === 'full') {
    const viewportStyle: React.CSSProperties = {
      zIndex: resolvedZIndex,
      height: vv.keyboardOpen && vv.height > 0 ? `${vv.height}px` : '100dvh',
      transform: vv.offsetTop ? `translateY(${vv.offsetTop}px)` : undefined,
    };

    return createPortal(
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={!hideHeader && title ? titleId : undefined}
        style={viewportStyle}
        className="fixed inset-x-0 top-0 flex flex-col bg-[var(--hm-bg)] text-[var(--hm-text)] overflow-hidden"
      >
        <div
          ref={panelRef}
          tabIndex={-1}
          className={`flex-1 min-h-0 flex flex-col outline-none ${className}`}
        >
          {!hideHeader && (
            <div
              className="shrink-0 border-b border-[var(--hm-border)] hm-chrome-bar flex items-center justify-between gap-2 min-h-[54px]"
              style={{
                paddingTop: 'var(--hm-safe-t)',
                paddingLeft: 'max(10px, var(--hm-safe-l))',
                paddingRight: 'max(12px, var(--hm-safe-r))',
              }}
            >
              <div className="flex items-center gap-2 min-w-0 flex-1 py-1.5">
                {dismissible && (
                  <GlassButton
                    size="sm"
                    onClick={onClose}
                    aria-label="关闭"
                    className={closeLabel ? '!px-3' : 'w-8 !px-0'}
                  >
                    {closeLabel ?? <X />}
                  </GlassButton>
                )}
                <div className="min-w-0 flex-1 px-0.5">
                  {title && (
                    <div id={titleId} className="text-[15px] font-semibold tracking-tight text-[var(--hm-text)] truncate leading-snug">
                      {title}
                    </div>
                  )}
                  {subtitle && (
                    <div className="text-[11px] text-[var(--hm-muted)] truncate leading-tight">
                      {subtitle}
                    </div>
                  )}
                </div>
              </div>
              {headerActions && (
                <div className="flex items-center gap-2 shrink-0 py-1">{headerActions}</div>
              )}
            </div>
          )}

          <div
            className={`flex-1 min-h-0 overflow-y-auto overscroll-contain px-4 py-4 ${bodyClassName}`}
            style={{
              paddingLeft: 'max(16px, var(--hm-safe-l))',
              paddingRight: 'max(16px, var(--hm-safe-r))',
              paddingBottom: footer ? undefined : vv.keyboardOpen ? '16px' : 'calc(18px + var(--hm-safe-b))',
            }}
          >
            {children}
          </div>

          {footer && (
            <div
              className="shrink-0 border-t border-[var(--hm-border)] hm-chrome-bar px-4 pt-3"
              style={{
                paddingLeft: 'max(16px, var(--hm-safe-l))',
                paddingRight: 'max(16px, var(--hm-safe-r))',
                paddingBottom: vv.keyboardOpen ? '12px' : 'calc(14px + var(--hm-safe-b))',
              }}
            >
              {footer}
            </div>
          )}
        </div>
      </div>,
      document.body
    );
  }

  /* 分支 2：移动端底部拖拽 Sheet（iOS 26 风格圆角弹层） */
  if (isMobileSheet) {
    const maxHeightStyle =
      vv.keyboardOpen && vv.height > 0
        ? `${Math.max(220, vv.height - 20)}px`
        : isShortLandscape
          ? '92dvh'
          : '86dvh';

    return createPortal(
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={!hideHeader && title ? titleId : undefined}
        style={{
          zIndex: resolvedZIndex,
          paddingBottom: vv.keyboardOpen ? `${vv.keyboardInset}px` : '0px',
        }}
        className="fixed inset-0 hm-modal-backdrop flex items-end justify-center"
        onPointerDown={handleBackdropPointerDown}
        onPointerCancel={handleBackdropPointerCancel}
        onClick={handleBackdropClick}
      >
        <div
          ref={panelRef}
          tabIndex={-1}
          onClick={(e) => e.stopPropagation()}
          style={{
            maxHeight: maxHeightStyle,
            transform: dragY > 0 ? `translateY(${dragY}px)` : undefined,
            transition: dragging ? 'none' : undefined,
          }}
          className={`hm-anim-sheet w-full rounded-t-[32px] border-t flex flex-col overflow-hidden outline-none hm-dialog ${className}`}
        >
          <div
            onPointerDown={handleDragStart}
            onPointerMove={handleDragMove}
            onPointerUp={handleDragEnd}
            onPointerCancel={handleDragEnd}
            onLostPointerCapture={handleDragEnd}
            style={{ touchAction: dismissible ? 'none' : undefined }}
            className="shrink-0 select-none"
          >
            {dismissible && (
              <div className="pt-2.5 pb-1.5 flex justify-center">
                <span className="w-10 h-1 rounded-full bg-black/20 dark:bg-white/25" aria-hidden="true" />
              </div>
            )}
            {!hideHeader && (
              <div
                className="px-4 pb-3 pt-1 border-b border-[var(--hm-border)] flex items-center justify-between gap-2"
                style={{
                  paddingLeft: 'max(18px, var(--hm-safe-l))',
                  paddingRight: 'max(14px, var(--hm-safe-r))',
                }}
              >
                <div className="min-w-0 flex-1">
                  {title && (
                    <div id={titleId} className="text-[15px] font-semibold tracking-tight text-[var(--hm-text)] truncate">
                      {title}
                    </div>
                  )}
                  {subtitle && (
                    <div className="text-[11.5px] text-[var(--hm-muted)] truncate mt-0.5">
                      {subtitle}
                    </div>
                  )}
                </div>
                <div className="flex items-center gap-2 shrink-0">
                  {headerActions}
                  {dismissible && (
                    <GlassButton
                      size="sm"
                      onClick={onClose}
                      aria-label="关闭"
                      className="w-8 !px-0"
                    >
                      <X />
                    </GlassButton>
                  )}
                </div>
              </div>
            )}
          </div>

          <div
            className={`flex-1 min-h-0 overflow-y-auto overscroll-contain px-4 py-3.5 ${bodyClassName}`}
            style={{
              paddingLeft: 'max(18px, var(--hm-safe-l))',
              paddingRight: 'max(18px, var(--hm-safe-r))',
              paddingBottom: footer ? undefined : vv.keyboardOpen ? '16px' : 'calc(18px + var(--hm-safe-b))',
            }}
          >
            {children}
          </div>

          {footer && (
            <div
              className="shrink-0 border-t border-[var(--hm-border)] bg-black/[0.02] dark:bg-white/[0.025] px-4 pt-3"
              style={{
                paddingLeft: 'max(18px, var(--hm-safe-l))',
                paddingRight: 'max(18px, var(--hm-safe-r))',
                paddingBottom: vv.keyboardOpen ? '12px' : 'calc(14px + var(--hm-safe-b))',
              }}
            >
              {footer}
            </div>
          )}
        </div>
      </div>,
      document.body
    );
  }

  /* 分支 3：桌面端右侧浮动 Inspector 抽屉（macOS Tahoe 风格） */
  if (desktop === 'drawer-right') {
    const widthCls = desktopMaxWidth || 'max-w-2xl';
    return createPortal(
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={!hideHeader && title ? titleId : undefined}
        style={{ zIndex: resolvedZIndex }}
        className="fixed inset-0 hm-modal-backdrop p-3 flex justify-end"
        onPointerDown={handleBackdropPointerDown}
        onPointerCancel={handleBackdropPointerCancel}
        onClick={handleBackdropClick}
      >
        <div
          ref={panelRef}
          tabIndex={-1}
          onClick={(e) => e.stopPropagation()}
          className={`hm-anim-drawer w-full ${widthCls} h-[calc(100dvh-24px)] rounded-[20px] border flex flex-col overflow-hidden outline-none hm-dialog ${className}`}
        >
          {!hideHeader && (
            <div className="px-6 py-4 border-b border-[var(--hm-border)] flex items-center justify-between gap-3 shrink-0">
              <div className="min-w-0">
                {title && <div id={titleId} className="text-[15px] font-semibold tracking-tight text-[var(--hm-text)] truncate">{title}</div>}
                {subtitle && <div className="text-xs text-[var(--hm-muted)] truncate mt-0.5">{subtitle}</div>}
              </div>
              <div className="flex items-center gap-2 shrink-0">
                {headerActions}
                {dismissible && (
                  <GlassButton
                    size="sm"
                    onClick={onClose}
                    aria-label="关闭"
                    className="w-8 !px-0"
                  >
                    <X />
                  </GlassButton>
                )}
              </div>
            </div>
          )}

          <div className={`flex-1 min-h-0 overflow-y-auto overscroll-contain p-6 ${bodyClassName}`}>
            {children}
          </div>

          {footer && (
            <div className="px-6 py-4 border-t border-[var(--hm-border)] bg-black/[0.02] dark:bg-white/[0.025] shrink-0">
              {footer}
            </div>
          )}
        </div>
      </div>,
      document.body
    );
  }

  /* 分支 4：桌面端居中磨砂模态框（Apple HIG 同心圆角 28px） */
  const widthCls = desktopMaxWidth || 'max-w-lg';
  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={!hideHeader && title ? titleId : undefined}
      style={{ zIndex: resolvedZIndex }}
      className="fixed inset-0 hm-modal-backdrop p-4 sm:p-6 flex items-center justify-center"
      onPointerDown={handleBackdropPointerDown}
      onPointerCancel={handleBackdropPointerCancel}
      onClick={handleBackdropClick}
    >
      <div
        ref={panelRef}
        tabIndex={-1}
        onClick={(e) => e.stopPropagation()}
        className={`hm-anim-dialog w-full ${widthCls} max-h-[90dvh] rounded-[20px] border flex flex-col overflow-hidden outline-none hm-dialog ${className}`}
      >
        {!hideHeader && (
          <div className="px-6 py-4 border-b border-[var(--hm-border)] flex items-center justify-between gap-3 shrink-0">
            <div className="min-w-0">
              {title && <div id={titleId} className="text-[15px] font-semibold tracking-tight text-[var(--hm-text)] truncate">{title}</div>}
              {subtitle && <div className="text-xs text-[var(--hm-muted)] truncate mt-0.5">{subtitle}</div>}
            </div>
            <div className="flex items-center gap-2 shrink-0">
              {headerActions}
              {dismissible && (
                <GlassButton
                  size="sm"
                  onClick={onClose}
                  aria-label="关闭"
                  className="w-8 !px-0"
                >
                  <X />
                </GlassButton>
              )}
            </div>
          </div>
        )}

        <div className={`flex-1 min-h-0 overflow-y-auto overscroll-contain p-6 ${bodyClassName}`}>
          {children}
        </div>

        {footer && (
          <div className="px-6 py-4 border-t border-[var(--hm-border)] bg-black/[0.02] dark:bg-white/[0.025] shrink-0">
            {footer}
          </div>
        )}
      </div>
    </div>,
    document.body
  );
};
