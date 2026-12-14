import React, { Suspense, useEffect, useRef, useState } from 'react';
import { lazyWithRetry as lazy } from '../ErrorBoundary';
import type { GlassSlideSize } from '@/components/liquid-glass/glass-slide-to-confirm';
import { copyToClipboard } from '../../api';
import { ensureQuickGlassTempo } from './GlassPrimitives';

/** 检测非变体前缀（无 `:`）的基础 Tailwind 工具类，避免默认类在样式表顺序中压过调用方 className */
function hasBaseUtility(className: string, pattern: RegExp): boolean {
  if (!className) return false;
  const tokens = className.trim().split(/\s+/);
  for (let i = 0; i < tokens.length; i += 1) {
    const tok = tokens[i];
    if (!tok || tok.includes(':')) continue;
    if (pattern.test(tok)) return true;
  }
  return false;
}

const RE_PAD_ALL = /^!?p-(?:\d+(?:\.\d+)?|\[[^\]]+\]|px)$/;
const RE_PAD_X = /^!?p[xlr]?-(?:\d+(?:\.\d+)?|\[[^\]]+\]|px)$/;
const RE_PAD_Y = /^!?p[ytb]?-(?:\d+(?:\.\d+)?|\[[^\]]+\]|px)$/;
const RE_FONT_SIZE = /^!?text-(?:xs|sm|base|lg|xl|[2-9]xl|\[(?:(?:\d|\.)[^\]]*|length:[^\]]*)\])$/;
const RE_GAP = /^!?gap(?:-[xy])?-(?:\d+(?:\.\d+)?|\[[^\]]+\]|px)$/;
const RE_LEADING = /^!?leading-(?:\S+)$/;

export type StatusTone = 'ok' | 'warn' | 'error' | 'info' | 'violet' | 'neutral';

const TONE_CLS: Record<StatusTone, string> = {
  ok: 'bg-hm-positive/10 text-hm-ok border-hm-positive/20',
  warn: 'bg-hm-caution/10 text-hm-warn border-hm-caution/25',
  error: 'bg-hm-negative/10 text-hm-error border-hm-negative/20',
  info: 'bg-hm-accent/10 text-hm-accent border-hm-accent/20',
  violet: 'bg-hm-violet/10 text-hm-violet border-hm-violet/20',
  neutral: 'hm-chip-neutral',
};

export const StatusPill: React.FC<{
  tone?: StatusTone;
  dot?: boolean;
  pulse?: boolean;
  className?: string;
  title?: string;
  children: React.ReactNode;
}> = ({ tone = 'neutral', dot = false, pulse = false, className = '', title, children }) => {
  const defaultGap = hasBaseUtility(className, RE_GAP) ? '' : 'gap-1.5';
  const defaultPx = hasBaseUtility(className, RE_PAD_X) ? '' : 'px-2.5';
  const defaultPy = hasBaseUtility(className, RE_PAD_Y) ? '' : 'py-0.5';
  const defaultText = hasBaseUtility(className, RE_FONT_SIZE) ? '' : 'text-[11px]';
  const defaultLeading = hasBaseUtility(className, RE_LEADING) ? '' : 'leading-4';

  return (
    <span
      data-export-badge=""
      title={title}
      className={`hm-status-pill items-center rounded-[7px] border font-medium whitespace-nowrap shrink-0 tabular-nums ${defaultGap} ${defaultPx} ${defaultPy} ${defaultText} ${defaultLeading} ${TONE_CLS[tone]} ${className}`}
    >
      {dot && (
        <span
          aria-hidden="true"
          className={`size-1.5 rounded-full shrink-0 bg-current ${pulse ? 'motion-safe:animate-pulse' : ''}`}
        />
      )}
      {children}
    </span>
  );
};

export type KpiBandTone = 'blue' | 'green' | 'indigo' | 'amber' | 'red';

/** 保留整卡键盘操作，独立传入留白的紧凑布局沿用调用方的尺寸。 */
export const GlassKpiCard: React.FC<{
  band?: KpiBandTone;
  onClick?: () => void;
  title?: string;
  className?: string;
  /** 是否对该 KPI 卡内的数值变动启用平滑补间动画（默认 true） */
  animateNumbers?: boolean;
  children: React.ReactNode;
}> = ({ band = 'blue', onClick, title, className = '', animateNumbers = true, children }) => {
  const interactive = Boolean(onClick);
  const hasAll = hasBaseUtility(className, RE_PAD_ALL);
  const hasX = hasAll || hasBaseUtility(className, RE_PAD_X);
  const hasY = hasAll || hasBaseUtility(className, RE_PAD_Y);
  const padCls = !hasX && !hasY ? 'p-4' : `${hasX ? '' : 'px-4'} ${hasY ? '' : 'py-4'}`.trim();

  return (
    <div
      data-tone={band}
      className={`hm-kpi-shell relative isolate ${
        interactive ? 'hm-kpi-shell-interactive cursor-pointer active:scale-[0.99]' : ''
      }`}
      onClick={onClick}
      role={interactive ? 'button' : undefined}
      tabIndex={interactive ? 0 : undefined}
      title={title}
      onKeyDown={
        interactive
          ? (e) => {
              if (e.target !== e.currentTarget) return;
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault();
                onClick?.();
              }
            }
          : undefined
      }
    >
      <div
        data-num-anim={animateNumbers ? 'kpi' : undefined}
        className={`hm-kpi-body relative h-full ${padCls} ${className}`}
      >
        {children}
      </div>
    </div>
  );
};

/**
 * Apple HIG 标准 Liquid Glass 确认弹窗（基于官方 GlassDialog alert 模式，按需懒加载）：
 * - `!open` 时直接 return null，彻底避免首屏静态拉入 glass-dialog / glass-slide-to-confirm / vendor-glass-core
 * - 普通异步确认：等待 onConfirm Promise 兑现后才关闭；若 reject 则安全捕获、保持弹窗开启允许重试，绝不丢弃异常
 * - 高危 slideToConfirm：绑定当前弹窗实例 sessionIdRef + 自动清理定时器，仅在 onConfirm 成功兑现且未关闭时 420ms 后关闭；
 *   若 reject，GlassSlideToConfirm 自动回弹起点并保留弹窗允许重试
 */
export interface ConfirmGlassDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: React.ReactNode;
  description?: React.ReactNode;
  icon?: React.ReactNode;
  confirmLabel?: string;
  cancelLabel?: string;
  /** 按 Apple HIG：用户主动选择的主操作用 solid；关闭编辑时「放弃更改」等额外破坏性选择用 destructive */
  confirmVariant?: 'solid' | 'destructive';
  confirmClassName?: string;
  onConfirm: () => unknown;
  /** 开启后用 GlassSlideToConfirm 替代普通确认按钮（适合删除主机、清空分片、吊销凭据等高危操作） */
  slideToConfirm?: boolean;
  slideLabel?: string;
  slidePendingLabel?: string;
  slideSuccessLabel?: string;
  slideSize?: GlassSlideSize;
  slideColor?: string;
  extraContent?: React.ReactNode;
}

const LazyGlassSlideToConfirm = lazy(() => {
  ensureQuickGlassTempo();
  return import('@/components/liquid-glass/glass-slide-to-confirm').then((m) => ({
    default: m.GlassSlideToConfirm,
  }));
});

const LazyConfirmDialogShell = lazy(async () => {
  ensureQuickGlassTempo();
  const {
    GlassDialog,
    GlassDialogClose,
    GlassDialogContent,
    GlassDialogDescription,
    GlassDialogFooter,
    GlassDialogIcon,
    GlassDialogTitle,
  } = await import('@/components/liquid-glass/glass-dialog');

  const Shell: React.FC<ConfirmGlassDialogProps> = ({
    open,
    onOpenChange,
    title,
    description,
    icon,
    confirmLabel = '确认',
    cancelLabel = '取消',
    confirmVariant = 'solid',
    confirmClassName = '',
    onConfirm,
    slideToConfirm = false,
    slideLabel,
    slidePendingLabel = '处理中…',
    slideSuccessLabel = '已完成',
    slideSize = 'sm',
    slideColor = 'bg-hm-danger text-white',
    extraContent,
  }) => {
    const mountedRef = useRef(true);
    const sessionRef = useRef(0);
    const inFlightRef = useRef(false);
    const inFlightPromiseRef = useRef<Promise<void> | null>(null);
    const closeTimerRef = useRef<number | null>(null);
    const [slideKey, setSlideKey] = useState(0);
    const [submitting, setSubmitting] = useState(false);

    const clearPendingClose = () => {
      if (closeTimerRef.current !== null) {
        window.clearTimeout(closeTimerRef.current);
        closeTimerRef.current = null;
      }
    };

    useEffect(() => {
      mountedRef.current = true;
      return () => {
        mountedRef.current = false;
        sessionRef.current += 1;
        inFlightRef.current = false;
        inFlightPromiseRef.current = null;
        clearPendingClose();
      };
    }, []);

    useEffect(() => {
      if (!open) {
        sessionRef.current += 1;
        inFlightRef.current = false;
        inFlightPromiseRef.current = null;
        clearPendingClose();
        setSubmitting(false);
        setSlideKey((k) => k + 1);
      }
    }, [open]);

    const handleActionConfirm = async () => {
      if (inFlightRef.current || submitting) return;
      inFlightRef.current = true;
      const mySession = sessionRef.current;
      setSubmitting(true);
      try {
        await onConfirm();
        if (mountedRef.current && sessionRef.current === mySession) {
          onOpenChange(false);
        }
      } catch {
        // 调用方已展示错误反馈；保留弹窗允许用户重试，且避免 unhandledrejection
      } finally {
        if (sessionRef.current === mySession) {
          inFlightRef.current = false;
          if (mountedRef.current) {
            setSubmitting(false);
          }
        }
      }
    };

    const handleSlideConfirm = (): Promise<void> => {
      if (inFlightRef.current) {
        return inFlightPromiseRef.current ?? Promise.resolve();
      }
      let resolveTask!: () => void;
      let rejectTask!: (reason?: unknown) => void;
      const task = new Promise<void>((res, rej) => {
        resolveTask = res;
        rejectTask = rej;
      });
      inFlightRef.current = true;
      inFlightPromiseRef.current = task;
      const mySession = sessionRef.current;
      setSubmitting(true);

      const finalize = () => {
        if (sessionRef.current === mySession) {
          inFlightRef.current = false;
          inFlightPromiseRef.current = null;
          if (mountedRef.current) {
            setSubmitting(false);
          }
        }
      };

      try {
        Promise.resolve(onConfirm()).then(
          () => {
            finalize();
            if (mountedRef.current && sessionRef.current === mySession) {
              clearPendingClose();
              closeTimerRef.current = window.setTimeout(() => {
                closeTimerRef.current = null;
                if (mountedRef.current && sessionRef.current === mySession) {
                  onOpenChange(false);
                }
              }, 420);
            }
            resolveTask();
          },
          (err) => {
            finalize();
            rejectTask(err);
          },
        );
      } catch (syncErr) {
        finalize();
        rejectTask(syncErr);
      }

      return task;
    };

    return (
      <GlassDialog
        alert
        open={open}
        onOpenChange={(next) => {
          if (!next && (submitting || inFlightRef.current)) return;
          if (!next) {
            sessionRef.current += 1;
            inFlightRef.current = false;
            inFlightPromiseRef.current = null;
            clearPendingClose();
          }
          onOpenChange(next);
        }}
      >
        <GlassDialogContent className={slideToConfirm ? 'w-[min(24rem,calc(100vw-2rem))]' : ''}>
          {icon && <GlassDialogIcon>{icon}</GlassDialogIcon>}
          <GlassDialogTitle>{title}</GlassDialogTitle>
          {description && <GlassDialogDescription>{description}</GlassDialogDescription>}
          {extraContent && <div className="text-xs leading-relaxed">{extraContent}</div>}
          {slideToConfirm ? (
            <div className="flex flex-col gap-3 pt-1">
              <Suspense
                fallback={
                  <div className="h-12 w-full rounded-full bg-black/[0.06] dark:bg-white/[0.10] hm-skeleton" />
                }
              >
                <LazyGlassSlideToConfirm
                  key={slideKey}
                  size={slideSize}
                  pendingLabel={slidePendingLabel}
                  successLabel={slideSuccessLabel}
                  fillClassName={slideColor}
                  onConfirm={handleSlideConfirm}
                >
                  {slideLabel || `滑动以${confirmLabel}`}
                </LazyGlassSlideToConfirm>
              </Suspense>
              <GlassDialogFooter>
                <GlassDialogClose disabled={submitting}>{cancelLabel}</GlassDialogClose>
              </GlassDialogFooter>
            </div>
          ) : (
            <GlassDialogFooter>
              <GlassDialogClose disabled={submitting}>{cancelLabel}</GlassDialogClose>
              <button
                type="button"
                data-glass-pick=""
                disabled={submitting}
                aria-busy={submitting || undefined}
                onClick={() => void handleActionConfirm()}
                className={`inline-flex h-12 shrink-0 cursor-pointer items-center justify-center gap-2 rounded-full px-5 text-[17px] leading-[22px] font-medium whitespace-nowrap outline-none transition-[background-color,scale,opacity] duration-150 select-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-hm-focus active:scale-[0.97] motion-reduce:active:scale-100 disabled:cursor-not-allowed disabled:opacity-45 ${
                  confirmVariant === 'destructive'
                    ? 'bg-current/10 text-hm-error hover:bg-current/15 group-data-[glass-tone=dark]/glass:text-hm-error'
                    : 'hm-primary font-semibold'
                } ${confirmClassName}`}
              >
                {submitting ? '处理中…' : confirmLabel}
              </button>
            </GlassDialogFooter>
          )}
        </GlassDialogContent>
      </GlassDialog>
    );
  };

  return { default: Shell };
});

export const ConfirmGlassDialog: React.FC<ConfirmGlassDialogProps> = (props) => {
  if (!props.open) return null;
  return (
    <Suspense fallback={null}>
      <LazyConfirmDialogShell {...props} />
    </Suspense>
  );
};

/** Apple HIG 区块标题栏 */
export const SectionHeader: React.FC<{
  title: React.ReactNode;
  subtitle?: React.ReactNode;
  icon?: React.ReactNode;
  actions?: React.ReactNode;
  className?: string;
}> = ({ title, subtitle, icon, actions, className = '' }) => (
  <div className={`flex flex-wrap items-center justify-between gap-3 ${className}`}>
    <div className="flex items-center gap-2.5 min-w-0">
      {icon && (
        <span className="flex size-8 shrink-0 items-center justify-center rounded-[10px] bg-hm-accent/12 text-hm-accent [&_svg]:size-4">
          {icon}
        </span>
      )}
      <div className="min-w-0">
        <h2 className="text-sm font-semibold tracking-tight text-[var(--hm-text)] truncate">{title}</h2>
        {subtitle && (
          <p className="text-[11.5px] text-[var(--hm-muted)] truncate mt-0.5">{subtitle}</p>
        )}
      </div>
    </div>
    {actions && <div className="flex max-w-full flex-wrap items-center gap-2">{actions}</div>}
  </div>
);

type PendingToastItem = {
  level: 'success' | 'error' | 'warning' | 'info';
  title: string;
  description?: string;
  action?: { label: string; onAction: () => unknown };
};

const toastActivationListeners = new Set<() => void>();
const pendingToasts: PendingToastItem[] = [];
let toastActivated = false;
let toasterReady = false;
let flushingToasts = false;

function flushPendingToasts(): void {
  if (flushingToasts || pendingToasts.length === 0) return;
  flushingToasts = true;
  void import('@ui-sdk/react/toast')
    .then(({ toast }) => {
      while (pendingToasts.length > 0) {
        const next = pendingToasts.shift()!;
        const payload = {
          title: next.title,
          description: next.description,
          ...(next.action ? { action: next.action } : {}),
        };
        if (next.level === 'success') toast.success(payload);
        else if (next.level === 'error') toast.error(payload);
        else if (next.level === 'warning') toast.warning(payload);
        else toast.info(payload);
      }
    })
    .catch(() => {
      pendingToasts.length = 0;
    })
    .finally(() => {
      flushingToasts = false;
      if (toasterReady && pendingToasts.length > 0) {
        flushPendingToasts();
      }
    });
}

/** 供 App 根组件订阅：仅在收到首条 toast 时按需挂载懒加载的 <GlassToaster gather={false} /> */
export function subscribeToastActivation(listener: () => void): () => void {
  toastActivationListeners.add(listener);
  if (toastActivated) {
    listener();
  }
  return () => {
    toastActivationListeners.delete(listener);
  };
}

/** 由懒加载的 GlassToaster 挂载后调用，冲刷等待中的首条通知避免倒计时提前消耗 */
export function markToasterReady(): void {
  toasterReady = true;
  flushPendingToasts();
}

function enqueueToast(item: PendingToastItem): void {
  if (pendingToasts.length >= 24) {
    pendingToasts.shift();
  }
  pendingToasts.push(item);
  if (!toastActivated) {
    toastActivated = true;
    toastActivationListeners.forEach((fn) => fn());
  }
  if (toasterReady) {
    flushPendingToasts();
  } else if (toastActivationListeners.size === 0) {
    // 兜底：若无宿主订阅，仍直接派发至 @ui-sdk/react/toast 队列
    flushPendingToasts();
  }
}

/** 全局 Liquid Glass Toast 快捷通知工具（完全懒加载，零首屏 vendor-glass-core / glass-toast 依赖） */
export const notify = {
  success: (title: string, description?: string) => enqueueToast({ level: 'success', title, description }),
  error: (title: string, description?: string) => enqueueToast({ level: 'error', title, description }),
  warning: (title: string, description?: string, action?: { label: string; onAction: () => unknown }) =>
    enqueueToast({ level: 'warning', title, description, action }),
  info: (title: string, description?: string) => enqueueToast({ level: 'info', title, description }),
};

/** 统一复制文本（内置非 HTTPS 内网 HTTP execCommand 降级）并弹出 Liquid Glass Toast */
export async function copyWithToast(text: string, label = '已复制到剪贴板'): Promise<boolean> {
  const ok = await copyToClipboard(text);
  if (ok) {
    notify.success(label);
    return true;
  }
  notify.error('复制失败', '请检查浏览器剪贴板权限或手动复制');
  return false;
}

/** 主标题已由顶栏提供。此行只放本页统计、筛选条件和可执行操作。 */
export function PageToolbar({ summary, children }: { summary?: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
      {summary && <div className="min-w-0 text-[13px] text-[var(--hm-muted)] tabular-nums">{summary}</div>}
      <div className="flex max-w-full flex-wrap items-center gap-2 ml-auto">{children}</div>
    </div>
  );
}
