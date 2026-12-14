import React from 'react';
import { Loader2 } from 'lucide-react';
import { BrandLogo } from './BrandLogo';

/** 通用 Shimmer 骨架块（深浅双主题原生适配，支持 reduced-motion） */
export const Skeleton: React.FC<{
  className?: string;
  style?: React.CSSProperties;
}> = ({ className = '', style }) => (
  <span
    aria-hidden="true"
    style={style}
    className={`hm-skeleton block rounded-lg ${className}`}
  />
);

/** 卡片 / 面板顶缘 2px 细流光不确定态进度条 */
export const TopLoadingBar: React.FC<{ className?: string }> = ({ className = '' }) => (
  <div
    aria-hidden="true"
    className={`hm-loading-track pointer-events-none h-[2.5px] w-full ${className}`}
  >
    <div className="hm-loading-bar" />
  </div>
);

/** 轻量 Apple 胶囊加载状态 */
export const LoadingPill: React.FC<{
  label?: string;
  compact?: boolean;
  inline?: boolean;
  className?: string;
}> = ({ label = '加载中', compact = false, inline = false, className = '' }) => {
  if (inline) {
    return (
      <span
        role="status"
        aria-live="polite"
        className={`inline-flex items-center gap-1.5 text-hm-accent whitespace-nowrap shrink-0 font-medium ${
          compact ? 'text-[10.5px]' : 'text-[11.5px]'
        } ${className}`}
      >
        <Loader2 className={`${compact ? 'w-3 h-3' : 'w-3.5 h-3.5'} animate-spin shrink-0`} />
        <span>{label}</span>
      </span>
    );
  }
  return (
    <div
      role="status"
      aria-live="polite"
      className={`hm-loading-pill inline-flex items-center gap-2 rounded-full select-none whitespace-nowrap ${
        compact ? 'px-3 py-1 text-[10.5px]' : 'px-4 py-1.5 text-xs font-medium'
      } ${className}`}
    >
      <Loader2
        className={`${compact ? 'w-3 h-3' : 'w-3.5 h-3.5'} text-hm-accent animate-spin shrink-0`}
      />
      <span>{label}</span>
    </div>
  );
};

/** 与 index.html 的首帧占位保持一致，加载时不挂载 WebGL。 */
export const AppSplashLoader: React.FC<{
  title?: string;
  subtitle?: string;
}> = ({ title = 'HostMoon', subtitle = '正在加载实时监控数据…' }) => (
  <div
    role="status"
    aria-live="polite"
    className="relative isolate min-h-dvh w-full flex items-center justify-center p-6 text-[var(--hm-text)] overflow-hidden"
  >
    <div className="flex flex-col items-center gap-4 text-center">
      <BrandLogo className="size-[52px]" />
      <div className="space-y-1">
        <div className="text-xl font-bold tracking-tight leading-tight">{title}</div>
        <div className="text-xs text-[var(--hm-muted)]">{subtitle}</div>
      </div>
      <div className="hm-loading-track w-36 h-[3px] rounded-full">
        <div className="hm-loading-bar" />
      </div>
    </div>
  </div>
);

/** 通用路由模块懒加载骨架屏 */
export const PageSkeleton: React.FC<{ label?: string }> = ({ label = '正在加载视图…' }) => (
  <div role="status" aria-live="polite" className="space-y-4 md:space-y-5">
    <div className="hm-card relative overflow-hidden p-4 flex flex-wrap items-center justify-between gap-3">
      <TopLoadingBar className="absolute top-0 inset-x-0" />
      <div className="flex items-center gap-2">
        <Skeleton className="h-9 w-28 rounded-full" />
        <Skeleton className="h-9 w-24 rounded-full" />
        <Skeleton className="h-9 w-24 rounded-full hidden sm:block" />
      </div>
      <LoadingPill inline label={label} />
    </div>

    <div className="grid grid-cols-2 lg:grid-cols-4 gap-3 md:gap-4">
      {[0, 1, 2, 3].map((i) => (
        <div key={i} className="hm-card p-4 space-y-2.5">
          <div className="flex items-center justify-between">
            <Skeleton className="h-3 w-20" />
            <Skeleton className="h-5 w-5 rounded-full" />
          </div>
          <Skeleton className="h-7 w-24" />
          <Skeleton className="h-2.5 w-32" />
        </div>
      ))}
    </div>

    <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
      {[0, 1, 2, 3, 4, 5].map((i) => (
        <div key={i} className="hm-card p-5 space-y-3">
          <div className="flex items-center justify-between gap-3">
            <div className="flex items-center gap-2 min-w-0 flex-1">
              <Skeleton className="w-2.5 h-2.5 rounded-full shrink-0" />
              <Skeleton className="h-4 w-36" />
            </div>
            <Skeleton className="h-5 w-12 rounded-full" />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <Skeleton className="h-6 w-full rounded-xl" />
            <Skeleton className="h-6 w-full rounded-xl" />
          </div>
          <Skeleton className="h-3 w-full" />
        </div>
      ))}
    </div>
  </div>
);

/** 主机 / 公开节点 3 列卡片网格骨架 */
export const NodeCardsSkeleton: React.FC<{
  count?: number;
  label?: string;
}> = ({ count = 6, label }) => (
  <div role="status" aria-live="polite" className="space-y-3">
    {label && (
      <div className="flex items-center justify-end px-0.5">
        <LoadingPill inline label={label} />
      </div>
    )}
    <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4 md:gap-5">
      {Array.from({ length: count }).map((_, idx) => (
        <div key={idx} className="hm-card p-5 space-y-3.5">
          <div className="flex items-start justify-between gap-2">
            <div className="space-y-2 flex-1 min-w-0">
              <div className="flex items-center gap-2">
                <Skeleton className="w-2 h-2 rounded-full shrink-0" />
                <Skeleton className="h-4" style={{ width: `${55 + ((idx * 17) % 30)}%` }} />
              </div>
              <div className="flex items-center gap-1.5">
                <Skeleton className="h-4 w-10 rounded-full" />
                <Skeleton className="h-3 w-12" />
              </div>
            </div>
            <Skeleton className="h-6 w-9 rounded-lg shrink-0" />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <div className="flex justify-between">
                <Skeleton className="h-2.5 w-7" />
                <Skeleton className="h-2.5 w-9" />
              </div>
              <Skeleton className="h-1.5 w-full rounded-full" />
            </div>
            <div className="space-y-1.5">
              <div className="flex justify-between">
                <Skeleton className="h-2.5 w-7" />
                <Skeleton className="h-2.5 w-9" />
              </div>
              <Skeleton className="h-1.5 w-full rounded-full" />
            </div>
          </div>
          <div className="flex items-center justify-between pt-2 border-t border-[var(--hm-border)]">
            <Skeleton className="h-3 w-28" />
            <Skeleton className="h-3 w-16" />
          </div>
        </div>
      ))}
    </div>
  </div>
);
