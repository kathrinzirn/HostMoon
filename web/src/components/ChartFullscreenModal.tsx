import React, { useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { CalendarRange, Minimize2, Smartphone, X } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { useIsMobile, useIsShortLandscape, useMediaQuery } from '../hooks/useMediaQuery';
import { useBodyScrollLock } from '../hooks/useBodyScrollLock';
import { useOverlayStackEntry } from './ui/Sheet';

const LANDSCAPE_HINT_KEY = 'hm_chart_fs_landscape_hint';

function formatShortSpan(fromMs: number, toMs: number): string {
  const f = new Date(fromMs);
  const t = new Date(toMs);
  const p = (n: number) => String(n).padStart(2, '0');
  const sameDay =
    f.getFullYear() === t.getFullYear() &&
    f.getMonth() === t.getMonth() &&
    f.getDate() === t.getDate();
  if (sameDay) {
    return `${p(f.getHours())}:${p(f.getMinutes())} ~ ${p(t.getHours())}:${p(t.getMinutes())}`;
  }
  return `${p(f.getMonth() + 1)}-${p(f.getDate())} ${p(f.getHours())}:${p(f.getMinutes())} ~ ${p(t.getMonth() + 1)}-${p(t.getDate())} ${p(t.getHours())}:${p(t.getMinutes())}`;
}

export interface ChartFullscreenModalProps {
  open: boolean;
  onClose: () => void;
  title: React.ReactNode;
  subtitle?: React.ReactNode;
  toolbar?: React.ReactNode;
  footer?: React.ReactNode;
  /** 移动端/全屏缩放后回写全局时间范围的可选回调 */
  onApplyTimeRange?: (fromMs: number, toMs: number) => void;
  /** 当前待应用的缩放窗口，配合 onApplyTimeRange 自动展示「应用为时间范围」按钮 */
  pendingTimeRange?: { fromMs: number; toMs: number } | null;
  /** 移动端全屏底部额外操作槽位（如自定义应用时间按钮） */
  mobileActions?: React.ReactNode;
  children: React.ReactNode;
}

export const ChartFullscreenModal: React.FC<ChartFullscreenModalProps> = (props) => {
  if (!props.open) return null;
  return <ChartFullscreenModalImpl {...props} />;
};

const ChartFullscreenModalImpl: React.FC<ChartFullscreenModalProps> = ({
  open,
  onClose,
  title,
  subtitle,
  toolbar,
  footer,
  onApplyTimeRange,
  pendingTimeRange,
  mobileActions,
  children,
}) => {
  const isMobile = useIsMobile();
  const isShortLandscape = useIsShortLandscape();
  const isPortrait = useMediaQuery('(orientation: portrait)');
  const isCompactFullscreen = isMobile || isShortLandscape;
  const titleId = React.useId();
  const hasTimeRange = Boolean(onApplyTimeRange);

  const [showLandscapeHint, setShowLandscapeHint] = useState(false);

  const { zIndex } = useOverlayStackEntry({
    open,
    onClose,
    dismissible: true,
    useHistory: isCompactFullscreen,
    isFullscreen: true,
    baseZIndex: 80,
  });

  useBodyScrollLock(open);

  // 竖屏手机首次进入全屏时轻提示横置手机，localStorage 记忆一次后不再打扰
  useEffect(() => {
    if (!open || !isMobile || !isPortrait || !hasTimeRange) {
      setShowLandscapeHint(false);
      return;
    }
    try {
      if (localStorage.getItem(LANDSCAPE_HINT_KEY) === '1') {
        setShowLandscapeHint(false);
        return;
      }
      localStorage.setItem(LANDSCAPE_HINT_KEY, '1');
      setShowLandscapeHint(true);
    } catch {
      setShowLandscapeHint(false);
    }
  }, [open, isMobile, isPortrait, hasTimeRange]);

  const dismissLandscapeHint = () => {
    setShowLandscapeHint(false);
    try {
      localStorage.setItem(LANDSCAPE_HINT_KEY, '1');
    } catch {
      // ignore storage errors
    }
  };

  if (!open || typeof document === 'undefined') return null;

  /* ============================================================
   * 移动端 / 矮横屏：紧凑顶栏 + 横置提示 + 底部操作槽位
   * ============================================================ */
  if (isCompactFullscreen) {
    const canApplyPending = Boolean(onApplyTimeRange && pendingTimeRange && pendingTimeRange.toMs > pendingTimeRange.fromMs);
    const hasBottomSection = Boolean(canApplyPending || mobileActions || footer);

    return createPortal(
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        style={{ zIndex }}
        className="fixed inset-0 h-dvh w-full bg-[var(--hm-surface-solid)] text-[var(--hm-text)] flex flex-col overflow-hidden"
      >
        {/* 紧凑顶栏，长标题与协议、采样数标签可横滑查看。 */}
        <div
          className="relative z-20 shrink-0 border-b border-[var(--hm-border)] hm-chrome-bar flex items-center justify-between gap-2 min-h-[48px] py-1"
          style={{
            paddingTop: 'max(4px, var(--hm-safe-t))',
            paddingLeft: 'max(12px, var(--hm-safe-l))',
            paddingRight: 'max(12px, var(--hm-safe-r))',
          }}
        >
          <div className="min-w-0 flex-1 py-1">
            <div id={titleId} className="hm-scroll-x text-[13px] font-semibold text-[var(--hm-text)] flex items-center gap-1.5 whitespace-nowrap [&>*]:shrink-0">
              {title}
            </div>
            {subtitle && !isShortLandscape && (
              <div className="hm-scroll-x text-[11px] text-[var(--hm-muted)] whitespace-nowrap tabular-nums mt-0.5">{subtitle}</div>
            )}
          </div>
          <GlassButton
            size="sm"
            material="tinted"
            onClick={onClose}
            aria-label="完成并退出全屏"
            className="hm-primary"
          >
            完成
          </GlassButton>
        </div>

        {/* 可选工具栏：独立横滑条不撑爆顶栏 */}
        {toolbar && (
          <div
            className="shrink-0 hm-scroll-x border-b border-[var(--hm-border)] hm-chrome-bar py-1.5 flex items-center gap-2"
            style={{
              paddingLeft: 'max(12px, var(--hm-safe-l))',
              paddingRight: 'max(12px, var(--hm-safe-r))',
            }}
          >
            {toolbar}
          </div>
        )}

        {/* 竖屏首次进入轻提示：横置手机查看更宽时间轴 */}
        {showLandscapeHint && (
          <div
            className="shrink-0 bg-[var(--hm-surface-2)] border-b border-[var(--hm-border)] py-1 flex items-center justify-between gap-2 text-[11px] text-[var(--hm-text-secondary)]"
            style={{
              paddingLeft: 'max(12px, var(--hm-safe-l))',
              paddingRight: 'max(8px, var(--hm-safe-r))',
            }}
          >
            <span className="flex items-center gap-1.5 min-w-0">
              <Smartphone className="size-4 rotate-90 shrink-0" />
              横置手机可查看更宽时间轴，双指可缩放
            </span>
            <button
              type="button"
              onClick={dismissLandscapeHint}
              aria-label="关闭横屏提示"
              className="p-2 rounded-lg text-current hover:bg-[var(--hm-surface-3)] shrink-0 transition-colors"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        )}

        {/* 全出血图表主体区 */}
        <div
          className="flex-1 min-h-0 flex flex-col p-2 overflow-hidden"
          style={{
            paddingLeft: 'max(8px, var(--hm-safe-l))',
            paddingRight: 'max(8px, var(--hm-safe-r))',
            paddingBottom: hasBottomSection ? '8px' : 'calc(8px + var(--hm-safe-b))',
          }}
        >
          {children}
        </div>

        {/* 底部操作槽位 / 图例（带安全区） */}
        {hasBottomSection && (
          <div
            className="shrink-0 border-t border-[var(--hm-border)] hm-chrome-bar pt-2 space-y-2"
            style={{
              paddingLeft: 'max(12px, var(--hm-safe-l))',
              paddingRight: 'max(12px, var(--hm-safe-r))',
              paddingBottom: 'calc(10px + var(--hm-safe-b))',
            }}
          >
            {canApplyPending && pendingTimeRange && onApplyTimeRange && (
              <div className="flex items-center justify-between gap-2">
                <span className="text-[11px] leading-4 font-mono font-medium text-[var(--hm-text)] tabular-nums">
                  {formatShortSpan(pendingTimeRange.fromMs, pendingTimeRange.toMs)}
                </span>
                <GlassButton
                  size="sm"
                  material="tinted"
                  icon={<CalendarRange />}
                  iconPosition="start"
                  onClick={() => {
                    onApplyTimeRange(pendingTimeRange.fromMs, pendingTimeRange.toMs);
                    onClose();
                  }}
                  className="hm-primary"
                >
                  应用为时间范围
                </GlassButton>
              </div>
            )}
            {mobileActions}
            {footer && <div className="overflow-auto overscroll-contain max-h-[26dvh]">{footer}</div>}
          </div>
        )}
      </div>,
      document.body
    );
  }

  /* ============================================================
   * 桌面端：工具栏可换行，图表使用不透明底色，避免底层页面干扰读数。
   * ============================================================ */
  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      style={{ zIndex }}
      className="fixed inset-0 h-dvh hm-modal-backdrop p-3 flex items-center justify-center"
      onClick={onClose}
    >
      <div
        className="w-full h-full hm-card hm-anim-dialog text-[var(--hm-text)] shadow-[var(--hm-shadow-float)] flex flex-col overflow-hidden"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="relative z-20 px-5 py-3 border-b border-[var(--hm-border)] hm-chrome-bar flex flex-wrap items-center gap-x-4 gap-y-2 shrink-0">
          <div className="flex flex-col items-start gap-1 min-w-0 max-w-full">
            <div id={titleId} className="text-[15px] leading-5 font-semibold text-[var(--hm-text)] flex flex-wrap items-center gap-2 min-w-0 max-w-full [overflow-wrap:anywhere]">
              {title}
            </div>
            {subtitle && (
              <div className="text-xs text-[var(--hm-muted)] tabular-nums flex flex-wrap items-center gap-2 max-w-full">{subtitle}</div>
            )}
          </div>

          <div className="ml-auto min-w-0 max-w-full flex flex-wrap items-center justify-end gap-2">
            {toolbar}
            {toolbar && <span className="w-px h-5 bg-[var(--hm-border-strong)] mx-1" aria-hidden="true" />}
            <GlassButton
              size="sm"
              icon={<Minimize2 />}
              iconPosition="start"
              onClick={onClose}
              title="退出全屏 (Esc)"
              aria-label="退出全屏"
              className="!px-3"
            >
              <span className="hidden sm:inline">退出全屏</span>
            </GlassButton>
            <GlassButton
              size="sm"
              icon={<X />}
              onClick={onClose}
              className="w-8 !px-0"
              title="关闭 (Esc)"
              aria-label="关闭全屏图表"
            />
          </div>
        </div>

        {/* 全屏高清图表主体区 */}
        <div className="flex-1 min-h-0 flex flex-col p-4 overflow-hidden">
          {children}
        </div>

        {/* 可选底栏（图例 / 汇总统计） */}
        {footer && (
          <div className="px-5 py-2.5 border-t border-[var(--hm-border)] hm-chrome-bar shrink-0 max-h-[30dvh] overflow-auto overscroll-contain">
            {footer}
          </div>
        )}
      </div>
    </div>,
    document.body
  );
};
