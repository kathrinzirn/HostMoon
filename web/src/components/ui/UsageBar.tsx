interface UsageBarProps {
  percent: number;
  warning?: number;
  critical?: number;
  stale?: boolean;
  className?: string;
}

/** 占用率由相邻文字给出。条形只在有真实比例时绘制，超额仍显示原百分比。 */
export function UsageBar({ percent, warning = 80, critical = 90, stale = false, className = '' }: UsageBarProps) {
  if (!Number.isFinite(percent)) return null;
  const color = stale ? 'bg-[var(--hm-muted)]/50'
    : percent >= critical ? 'bg-hm-negative'
    : percent >= warning ? 'bg-hm-caution' : 'bg-[var(--hm-meter)]';
  return (
    <div aria-hidden="true" className={`h-[5px] min-w-0 flex-1 overflow-hidden rounded-full bg-[var(--hm-surface-3)] ${className}`}>
      <div
        className={`h-full rounded-full motion-safe:transition-transform motion-safe:duration-300 ease-out motion-reduce:transition-none ${color}`}
        style={{ transform: `translateX(${Math.min(100, Math.max(0, percent)) - 100}%)` }}
      />
    </div>
  );
}
