// hm:if network
import { ViewportGlobeFrame } from '../ViewportGlobeFrame';
// hm:end
import React from 'react';
import { LoadingPill, Skeleton, TopLoadingBar, NodeCardsSkeleton } from './ShellLoading';

export { LoadingPill, Skeleton, TopLoadingBar, NodeCardsSkeleton } from './ShellLoading';

// hm:if network
/** 扁平矢量 3D 地球加载占位 */
export const GlobeLoadingPlaceholder: React.FC<{
  height: number | string;
  compact?: boolean;
  fullBleed?: boolean;
  label?: string;
}> = ({ height, compact = false, fullBleed = false, label }) => {
  const text = label || (compact ? '加载中' : '正在加载地图…');
  return (
    <div
      role="status"
      aria-live="polite"
      style={{ height }}
      className={`relative overflow-hidden flex items-center justify-center bg-[var(--hm-surface-2)] ${
        fullBleed ? 'flex-1 min-h-0 w-full h-full' : 'w-full rounded-[16px] border border-[var(--hm-border)]'
      }`}
    >
      <TopLoadingBar className="absolute top-0 inset-x-0 z-10" />
      <svg
        aria-hidden="true"
        viewBox="0 0 240 240"
        className={`pointer-events-none select-none opacity-65 ${
          compact ? 'h-[116%] w-auto' : 'h-[118%] w-auto'
        }`}
      >
        <circle cx="120" cy="120" r="98" className="fill-hm-accent/6 stroke-current/18" strokeWidth="1" />
        <ellipse cx="120" cy="120" rx="52" ry="98" fill="none" className="stroke-current/14" strokeWidth="0.8" />
        <ellipse cx="120" cy="120" rx="84" ry="98" fill="none" className="stroke-current/10" strokeWidth="0.7" />
        <line x1="22" y1="120" x2="218" y2="120" className="stroke-current/14" strokeWidth="0.8" />
        <ellipse cx="120" cy="82" rx="90" ry="18" fill="none" className="stroke-current/10" strokeWidth="0.7" />
        <ellipse cx="120" cy="158" rx="90" ry="18" fill="none" className="stroke-current/10" strokeWidth="0.7" />
      </svg>
      <LoadingPill compact={compact} label={text} className="absolute z-10" />
    </div>
  );
};
// hm:end

/** 折线图 / SmokePing 趋势图加载骨架 */
export const ChartLoadingSkeleton: React.FC<{
  height?: number;
  compact?: boolean;
  label?: string;
  showLegendPills?: boolean;
  legendCount?: number;
}> = ({
  height = 280,
  compact = false,
  label = '正在加载延迟趋势…',
  showLegendPills = false,
  legendCount = 6,
}) => (
  <div role="status" aria-live="polite" className="space-y-3">
    <div
      style={{ height }}
      className="relative overflow-hidden rounded-[16px] border border-[var(--hm-border)] bg-[var(--hm-surface-2)] flex flex-col justify-between p-4"
    >
      <TopLoadingBar className="absolute top-0 inset-x-0 z-10" />

      <div className="flex-1 flex flex-col justify-between py-1">
        {[0, 1, 2, 3].map((row) => (
          <div key={row} className="flex items-center gap-3">
            <Skeleton className="h-2.5 w-8 shrink-0 rounded-sm" />
            <div className="flex-1 border-t border-dashed border-[var(--hm-border)]" />
          </div>
        ))}
      </div>

      <svg
        aria-hidden="true"
        viewBox="0 0 600 140"
        preserveAspectRatio="none"
        className="pointer-events-none absolute inset-x-12 inset-y-6 w-[calc(100%-64px)] h-[calc(100%-48px)] opacity-50"
      >
        <path
          d="M0,104 L46,98 L92,102 L140,86 L188,92 L236,80 L282,88 L330,74 L378,82 L426,70 L472,78 L520,66 L562,72 L600,64"
          fill="none"
          className="stroke-hm-accent/45"
          strokeWidth="1.75"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
        <path
          d="M0,122 L52,118 L104,120 L156,112 L208,116 L260,108 L312,113 L364,104 L416,109 L468,103 L520,106 L600,100"
          fill="none"
          className="stroke-hm-ok/40"
          strokeWidth="1.5"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
        <path
          d="M0,62 L48,58 L96,65 L144,50 L192,57 L240,46 L288,52 L336,42 L384,48 L432,39 L480,44 L540,36 L600,40"
          fill="none"
          className="stroke-[#8E8E93]/35"
          strokeWidth="1.35"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      </svg>

      <div className="flex items-center justify-between pl-11 pt-2">
        {[0, 1, 2, 3, 4].map((col) => (
          <Skeleton key={col} className="h-2.5 w-10 rounded-sm" />
        ))}
      </div>

      <div className="absolute inset-0 flex items-center justify-center pointer-events-none">
        <LoadingPill compact={compact} label={label} />
      </div>
    </div>

    {showLegendPills && (
      <div className="pt-2 border-t border-[var(--hm-border)] flex flex-wrap gap-2">
        {Array.from({ length: legendCount }).map((_, idx) => (
          <div
            key={idx}
            className="inline-flex items-center gap-2 px-3 py-1.5 rounded-full border border-[var(--hm-border)] bg-[var(--hm-surface-2)]"
          >
            <Skeleton className="w-2.5 h-2.5 rounded-full" />
            <Skeleton className="h-3" style={{ width: `${88 + ((idx * 23) % 52)}px` }} />
            <Skeleton className="h-3 w-11" />
          </div>
        ))}
      </div>
    )}
  </div>
);

// hm:if network
/** 地区 / 节点延迟排行列表骨架 */
export const RankListSkeleton: React.FC<{
  rows?: number;
  twoLine?: boolean;
  mobile?: boolean;
}> = ({ rows = 7, twoLine = false, mobile = false }) => {
  const widths = [32, 46, 54, 62, 74, 82, 68, 58, 76, 48];
  const labelWidths = [62, 54, 72, 48, 66, 58, 70, 52, 64, 56];
  return (
    <div role="status" aria-live="polite" aria-label="正在加载排行数据" className="space-y-1.5">
      {Array.from({ length: rows }).map((_, idx) => (
        <div
          key={idx}
          className={`relative overflow-hidden flex items-center justify-between border border-[var(--hm-border)] bg-[var(--hm-surface-2)] ${
            mobile ? 'min-h-[44px] px-3.5 py-2 rounded-2xl' : 'px-3 py-2 rounded-xl'
          }`}
        >
          <span
            aria-hidden="true"
            className="pointer-events-none absolute inset-y-0 left-0 bg-hm-accent/[0.05]"
            style={{ width: `${widths[idx % widths.length]}%` }}
          />
          <div className="relative z-10 min-w-0 flex-1 pr-3 space-y-1.5">
            <div className="flex items-center gap-1.5">
              <Skeleton className="h-2.5 w-3.5 shrink-0 rounded-sm" />
              <Skeleton className="h-3" style={{ width: `${labelWidths[idx % labelWidths.length]}%` }} />
            </div>
            {twoLine && <Skeleton className="h-2.5 w-28 rounded-sm opacity-80" />}
          </div>
          <Skeleton className="relative z-10 h-3.5 w-12 shrink-0 rounded-full" />
        </div>
      ))}
    </div>
  );
};
// hm:end

/** 表格行骨架 */
export const TableRowsSkeleton: React.FC<{
  rows?: number;
  cols?: number;
}> = ({ rows = 6, cols = 6 }) => (
  <>
    {Array.from({ length: rows }).map((_, rIdx) => (
      <tr key={rIdx} aria-hidden="true">
        {Array.from({ length: cols }).map((__, cIdx) => (
          <td key={cIdx} className="py-3 px-3.5">
            <Skeleton
              className="h-3.5"
              style={{
                width:
                  cIdx === 0
                    ? `${58 + ((rIdx * 17) % 30)}%`
                    : cIdx === cols - 1
                      ? '56px'
                      : `${42 + (((rIdx + cIdx) * 19) % 40)}%`,
              }}
            />
          </td>
        ))}
      </tr>
    ))}
  </>
);

// hm:if network
/** 中国四网（全宽回国路由 3D 地球 + 折叠单行 3 城路径卡）加载骨架 */
export const ChinaMatrixSkeleton: React.FC<{ label?: string }> = ({
  label = '正在加载四网路由与延迟…',
}) => (
  <div role="status" aria-live="polite" className="space-y-3.5">
    {/* 顶部全宽 3D 回国路由地球占位 */}
    <ViewportGlobeFrame className="hm-china-globe-stage hm-card !rounded-[20px] relative overflow-hidden flex flex-col">
      <GlobeLoadingPlaceholder height="100%" fullBleed label={label} />
      <div className="pointer-events-none absolute top-2.5 left-3 z-10 inline-flex h-[26px] items-center gap-1.5 px-2.5 rounded-full border border-[var(--hm-border)] bg-white/80 dark:bg-[#0e1524]/78">
        <Skeleton className="size-2 rounded-full" />
        <Skeleton className="h-3 w-8 rounded-full" />
        <Skeleton className="h-2.5 w-11 rounded-full" />
      </div>
      <div className="hm-card !rounded-[20px] absolute inset-x-3 bottom-3 max-h-[50%] overflow-hidden">
        <TopLoadingBar className="absolute top-0 inset-x-0" />
        <div className="p-2.5 md:p-3">
          <div className="grid grid-cols-1 md:grid-cols-[156px_repeat(3,minmax(0,1fr))] gap-2 items-stretch">
            <div className="flex md:flex-col justify-between gap-2 px-2.5 py-2 rounded-[11px] bg-[var(--hm-surface-2)]/55">
              <div className="flex items-center gap-1.5">
                <Skeleton className="size-1.5 rounded-full" />
                <Skeleton className="h-3.5 w-10" />
                <Skeleton className="h-2.5 w-11 ml-auto" />
              </div>
              <div className="flex items-center justify-between gap-2">
                <Skeleton className="h-2.5 w-10" />
                <Skeleton className="h-5 w-11 rounded-full" />
              </div>
            </div>
            {[0, 1, 2].map((index) => (
              <div
                key={index}
                className="rounded-[13px] border border-[var(--hm-border)] bg-[var(--hm-surface-2)] p-3 space-y-2.5"
              >
                <div className="flex items-baseline justify-between gap-2">
                  <div className="inline-flex items-center gap-1.5">
                    <Skeleton className="size-2.5 rounded-full" />
                    <Skeleton className="h-3.5 w-8" />
                  </div>
                  <div className="inline-flex items-baseline gap-2">
                    <Skeleton className="h-4 w-14" />
                    <Skeleton className="h-2.5 w-12 hidden sm:inline-block" />
                  </div>
                </div>
                <div className="flex items-center justify-between gap-2">
                  <Skeleton className="h-4 w-16 rounded-full" />
                  <Skeleton className="h-2.5 w-12" />
                </div>
              </div>
            ))}
          </div>
        </div>
        <div className="h-8 border-t border-[var(--hm-border)] bg-[var(--hm-surface-2)]/30 flex items-center justify-center">
          <Skeleton className="h-2.5 w-28 rounded-full" />
        </div>
      </div>
    </ViewportGlobeFrame>
  </div>
);
// hm:end


export const PublicPortalSkeleton: React.FC = () => {
  // hm:if network
  return (
    <ViewportGlobeFrame className="hm-global-globe-stage hm-card overflow-hidden">
      <GlobeLoadingPlaceholder height="100%" fullBleed label="正在加载状态数据…" />
    </ViewportGlobeFrame>
  );
  // hm:end
  return <NodeCardsSkeleton label="正在加载状态数据…" />;
};

/** 主机全景详情页加载骨架 */
export const HostDetailSkeleton: React.FC = () => (
  <div role="status" aria-live="polite" className="space-y-4 md:space-y-5">
    <div className="hm-card relative overflow-hidden p-5 space-y-4">
      <TopLoadingBar className="absolute top-0 inset-x-0" />
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-3">
          <Skeleton className="h-9 w-9 rounded-full" />
          <div className="space-y-1.5">
            <Skeleton className="h-5 w-48" />
            <Skeleton className="h-3 w-32" />
          </div>
        </div>
        <LoadingPill inline label="正在加载主机全景数据…" />
      </div>
      <div className="flex flex-wrap items-center gap-2 pt-3 border-t border-[var(--hm-border)]">
        {[0, 1, 2, 3, 4].map((i) => (
          <Skeleton key={i} className="h-6 w-20 rounded-full" />
        ))}
      </div>
    </div>

    <div className="grid grid-cols-2 lg:grid-cols-4 gap-3 md:gap-4">
      {[0, 1, 2, 3].map((i) => (
        <div key={i} className="hm-card p-4 space-y-2.5">
          <Skeleton className="h-3 w-20" />
          <Skeleton className="h-7 w-24" />
          <Skeleton className="h-1.5 w-full rounded-full" />
        </div>
      ))}
    </div>

    <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
      <div className="hm-card p-5 space-y-3">
        <Skeleton className="h-4 w-32" />
        <ChartLoadingSkeleton height={220} compact label="加载性能曲线…" />
      </div>
      <div className="hm-card p-5 space-y-3">
        <Skeleton className="h-4 w-32" />
        <ChartLoadingSkeleton height={220} compact label="加载网络流量…" />
      </div>
    </div>
  </div>
);
