import React from 'react';
import { Pin, X } from 'lucide-react';

export interface CompactChartLegendEntry {
  key: string;
  shortLabel: string;
  fullLabel: string;
  color: string;
  tag?: string;
  pinned?: boolean;
  hidden?: boolean;
  onUnpin?: () => void;
  /** 可选：移除该条曲线（支持普通已选曲线与已固定曲线直接点 × 关闭） */
  onRemove?: () => void;
}

export interface CompactChartLegendProps {
  items: ReadonlyArray<CompactChartLegendEntry>;
  onToggleKey?: (key: string) => void;
  /** 可选：鼠标悬停/离开图例胶囊时回调对应曲线 key（用于与地图路径联动高亮） */
  onHoverKey?: (key: string | null) => void;
  /** 可选右侧紧凑状态说明或动作 */
  className?: string;
}

/**
 * 独立 DOM 流的自适应交互图例胶囊栏（用于同屏叠加图与延迟分布直方图）：
 * - 彻底取代 ECharts 内置容易遮挡曲线或出现 `◀ 1/3 ▶` 翻页折叠的 legend；
 * - 桌面端流式自然排布且每颗受控最大宽度防单条超长撑破行；
 * - 移动端单行横向滚动（hm-scroll-x）节省垂直空间；
 * - 点击胶囊可切换曲线显隐，固定曲线带天蓝图钉标识与可选快捷取消按钮。
 */
export const CompactChartLegend: React.FC<CompactChartLegendProps> = ({
  items,
  onToggleKey,
  onHoverKey,
  className = '',
}) => {
  if (items.length === 0) return null;

  return (
    <div
      className={`hm-scroll-x md:overflow-visible flex md:flex-wrap flex-nowrap items-center gap-1.5 pb-0.5 md:pb-0 ${className}`}
      role="group"
      aria-label="图表曲线图例"
    >
      {items.map((it) => {
        const isHidden = Boolean(it.hidden);
        return (
          <div
            key={it.key}
            onMouseEnter={onHoverKey && !isHidden ? () => onHoverKey(it.key) : undefined}
            onMouseLeave={onHoverKey ? () => onHoverKey(null) : undefined}
            className={`inline-flex items-center max-w-[260px] sm:max-w-[300px] shrink-0 rounded-full border text-[11px] leading-none transition-colors ${
              isHidden
                ? 'border-[var(--hm-border)] bg-transparent text-[var(--hm-muted)] opacity-50'
                : it.pinned
                  ? 'border-hm-accent/35 bg-hm-accent/10 text-[var(--hm-text)]'
                  : 'border-[var(--hm-border)] bg-[var(--hm-surface-2)] text-[var(--hm-text)] hover:border-[var(--hm-border-strong)] hover:bg-[var(--hm-surface-3)]'
            }`}
          >
            <button
              type="button"
              onClick={() => onToggleKey?.(it.key)}
              title={`${it.fullLabel}${it.pinned ? '（已临时固定）' : ''}${onToggleKey ? ' · 点击隐藏/显示' : ''}`}
              aria-pressed={!isHidden}
              className="inline-flex items-center gap-1.5 h-6 px-2.5 min-w-0 max-w-full hover:text-hm-accent transition-colors cursor-pointer"
            >
              <span
                className="w-2.5 h-2.5 rounded-full shrink-0 ring-1 ring-inset ring-black/15 dark:ring-white/15"
                style={{ backgroundColor: it.color, opacity: isHidden ? 0.35 : 1 }}
              />
              {it.pinned && (
                <Pin className="w-2.5 h-2.5 text-hm-accent fill-current shrink-0" aria-label="已固定" />
              )}
              <span className={`truncate font-medium ${isHidden ? 'line-through' : ''}`}>
                {it.shortLabel}
              </span>
              {it.tag && (
                <span className="px-1.5 py-0.5 rounded-full bg-black/[0.06] dark:bg-white/[0.09] text-[10px] font-mono text-[var(--hm-muted)] whitespace-nowrap shrink-0 tabular-nums">
                  {it.tag}
                </span>
              )}
            </button>
            {(it.onRemove || (it.pinned && it.onUnpin)) && (
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  if (it.onRemove) {
                    it.onRemove();
                  } else {
                    it.onUnpin?.();
                  }
                }}
                title={it.onRemove ? (it.pinned ? '取消固定并移除曲线' : '移除曲线') : '取消临时固定'}
                aria-label={
                  it.onRemove
                    ? `移除曲线 ${it.fullLabel}`
                    : `取消固定 ${it.fullLabel}`
                }
                className={`h-6 w-5.5 pr-0.5 rounded-r-full inline-flex items-center justify-center border-l text-[var(--hm-muted)] hover:text-hm-error transition-colors shrink-0 cursor-pointer ${
                  it.pinned
                    ? 'border-hm-accent/20'
                    : 'border-[var(--hm-border)]'
                }`}
              >
                <X className="w-2.5 h-2.5" />
              </button>
            )}
          </div>
        );
      })}
    </div>
  );
};
