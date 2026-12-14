import React, { useEffect, useLayoutEffect, useRef, useState } from 'react';

const useIsomorphicLayoutEffect = typeof window !== 'undefined' ? useLayoutEffect : useEffect;

export interface SegmentedOption<T extends string = string> {
  value: T;
  label: React.ReactNode;
  /** 窄屏横滑模式下的短标题。全组选项均提供时等宽排布，完整标题仍供读屏使用。 */
  compactLabel?: string;
  icon?: React.ReactNode;
  disabled?: boolean;
  title?: string;
  badge?: number;
  'aria-label'?: string;
}

export interface SegmentedControlProps<T extends string = string> {
  value: T;
  onChange: (value: T) => void;
  options: SegmentedOption<T>[];
  size?: 'xs' | 'sm' | 'md' | 'lg';
  mono?: boolean;
  wrap?: boolean;
  /** 等分撑满父容器宽度 */
  fill?: boolean;
  /** 允许横向平滑滚动并将当前激活项居中对齐（适配移动端窄屏多选项） */
  scrollable?: boolean;
  className?: string;
  'aria-label'?: string;
}

interface IndicatorBox {
  x: number;
  y: number;
  w: number;
  h: number;
  animate: boolean;
}

const THUMB_SURFACE_CLS = 'hm-seg-thumb';

/**
 * 全站统一液态玻璃分段切换控件：
 * - 基于 offsetLeft/Top + translate3d 的丝滑 Apple macOS Tahoe 滑动胶囊（零 WebGL2 / 零溢出裁切 / 免疫祖先 transform 动画错位）
 * - 完整支持 role="radiogroup" / role="radio"、键盘左右/Home/End 焦点漫游、fill、scrollable、wrap 与 badge
 */
export function SegmentedControl<T extends string = string>({
  value,
  onChange,
  options,
  size = 'sm',
  mono = false,
  wrap = false,
  fill = false,
  scrollable = false,
  className = '',
  'aria-label': ariaLabel = '切换视图',
}: SegmentedControlProps<T>) {
  const scrollRef = useRef<HTMLDivElement>(null);
  const trackRef = useRef<HTMLDivElement>(null);
  const btnRefs = useRef<Record<string, HTMLButtonElement | null>>({});
  const prevValueRef = useRef<T>(value);
  const [indicator, setIndicator] = useState<IndicatorBox | null>(null);
  const optionOrder = options.map((o) => o.value).join('\0');

  const compact = scrollable && options.every((o) => !!o.compactLabel);
  const stretch = compact || fill;
  const hasMatchedValue = options.some((o) => o.value === value && !o.disabled);

  useIsomorphicLayoutEffect(() => {
    const trackEl = trackRef.current;
    const activeBtn = hasMatchedValue ? btnRefs.current[value] : null;
    if (!trackEl || !activeBtn) {
      setIndicator(null);
      prevValueRef.current = value;
      return;
    }

    const scroller = scrollable ? scrollRef.current : null;
    const updateEdges = () => {
      if (!scroller) return;
      const left = scroller.scrollLeft;
      const right = scroller.scrollWidth - scroller.clientWidth - left;
      scroller.classList.toggle('hm-seg-more-left', left > 2);
      scroller.classList.toggle('hm-seg-more-right', right > 2);
    };
    let lastWidth = -1;
    let lastX = -1;
    let lastW = -1;
    const measure = (allowAnimate: boolean) => {
      const w = activeBtn.offsetWidth;
      const h = activeBtn.offsetHeight;
      if (w < 2 || h < 2) return;
      const x = activeBtn.offsetLeft;
      const y = activeBtn.offsetTop;
      if (scroller) {
        const width = scroller.clientWidth;
        if (width !== lastWidth || lastX !== x || lastW !== w) {
          lastWidth = width;
          lastX = x;
          lastW = w;
          const left = scroller.scrollLeft;
          if (scroller.scrollWidth > width + 2 && (allowAnimate || x < left || x + w > left + width)) {
            const target = Math.max(0, Math.round(x - (width - w) / 2));
            const smooth = allowAnimate && !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
            if (scroller.scrollTo) scroller.scrollTo({ left: target, behavior: smooth ? 'smooth' : 'auto' });
            else scroller.scrollLeft = target;
          }
        }
        updateEdges();
      }
      // 初次 ResizeObserver 回调经常与点击同帧。坐标不变时不要撤销刚开始的滑动。
      setIndicator((prev) =>
        prev && prev.x === x && prev.y === y && prev.w === w && prev.h === h
          ? prev
          : { x, y, w, h, animate: allowAnimate && prev !== null },
      );
    };

    const valueChanged = prevValueRef.current !== value;
    prevValueRef.current = value;
    measure(valueChanged);

    scroller?.addEventListener('scroll', updateEdges, { passive: true });
    const ro = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(() => measure(false));
    ro?.observe(trackEl);
    if (scroller) ro?.observe(scroller);
    // 其它选项的计数、图标或文案变化也会挪动选中项，而选中项本身未必变宽。
    for (const btn of trackEl.querySelectorAll('button[role="radio"]')) ro?.observe(btn);
    return () => {
      ro?.disconnect();
      scroller?.removeEventListener('scroll', updateEdges);
    };
  }, [value, hasMatchedValue, optionOrder, size, wrap, fill, scrollable, compact]);

  // 按外框总高严格对齐 Liquid Glass 同行标准：xs=28px, sm=32px, md=40px, lg=48px（与 GlassButton / GlassInput / SelectDropdown 像素级齐平）
  const trackSizeCls = wrap
    ? 'p-[3px]'
    : size === 'xs'
      ? 'h-7 mobile:h-8 p-[3px]'
      : size === 'lg'
        ? 'h-12 p-[3px]'
        : size === 'md'
          ? 'h-10 p-[3px]'
          : 'h-8 mobile:h-9 p-[3px]';

  const itemSizeCls =
    size === 'xs'
      ? `${wrap ? 'h-5 mobile:h-6' : 'h-full'} px-2.5 text-[11px] gap-1 [&_svg]:size-3`
      : size === 'lg'
        ? `${wrap ? 'h-10' : 'h-full'} px-4 text-sm gap-2 [&_svg]:size-4`
        : size === 'md'
          ? `${wrap ? 'h-8' : 'h-full'} px-3.5 text-[13px] gap-1.5 [&_svg]:size-3.5`
          : `${wrap ? 'h-6' : 'h-full'} px-2.5 text-xs gap-1.5 [&_svg]:size-3.5`;

  const firstEnabled = options.find((o) => !o.disabled)?.value;

  const handleKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const enabled = options.filter((o) => !o.disabled);
    if (enabled.length <= 1) return;
    const curIdx = enabled.findIndex((o) => o.value === value);
    let nextIdx = -1;
    if (e.key === 'ArrowRight' || e.key === 'ArrowDown') {
      nextIdx = curIdx >= 0 ? (curIdx + 1) % enabled.length : 0;
    } else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') {
      nextIdx = curIdx >= 0 ? (curIdx - 1 + enabled.length) % enabled.length : enabled.length - 1;
    } else if (e.key === 'Home') {
      nextIdx = 0;
    } else if (e.key === 'End') {
      nextIdx = enabled.length - 1;
    }
    if (nextIdx >= 0) {
      e.preventDefault();
      const target = enabled[nextIdx];
      onChange(target.value);
      btnRefs.current[target.value]?.focus({ preventScroll: scrollable });
    }
  };

  const track = (
    <div
      ref={trackRef}
      role="radiogroup"
      aria-label={ariaLabel}
      onKeyDown={handleKeyDown}
      className={`hm-seg-track relative isolate ${
        stretch ? 'flex w-full' : 'inline-flex'
      } items-center gap-0.5 ${
        wrap ? 'flex-wrap rounded-xl' : 'flex-nowrap rounded-[var(--hm-control-radius)]'
      } ${trackSizeCls} ${wrap ? 'max-w-full min-w-0' : 'shrink-0'} ${
        mono ? 'font-mono' : ''
      } ${!scrollable ? className : ''}`}
    >
      {indicator && (
        <span
          aria-hidden="true"
          style={{
            width: indicator.w,
            height: indicator.h,
            transform: `translate3d(${indicator.x}px, ${indicator.y}px, 0)`,
          }}
          className={`pointer-events-none absolute top-0 left-0 z-10 ${THUMB_SURFACE_CLS} ${
            indicator.animate
              ? 'transition-[transform,width,height] duration-[220ms] ease-[cubic-bezier(0.22,1,0.36,1)] motion-reduce:transition-none'
              : ''
          }`}
        />
      )}
      {options.map((opt) => {
        const active = opt.value === value;
        const tabIndex = opt.disabled ? -1 : active || (!hasMatchedValue && opt.value === firstEnabled) ? 0 : -1;
        const showInlineHighlight = active && !indicator;
        const hasTextLabel = opt.label !== '' && opt.label !== null && opt.label !== undefined;
        const fullLabel = compact && typeof opt.label === 'string' ? opt.label : undefined;
        const hasBadge = typeof opt.badge === 'number' && opt.badge > 0;
        const iconOnly = Boolean(opt.icon) && !hasTextLabel && !hasBadge;
        const iconOnlyCls = iconOnly
          ? size === 'xs'
            ? '!px-0 w-[26px] !gap-0'
            : size === 'lg'
              ? '!px-0 w-10 !gap-0'
              : size === 'md'
                ? '!px-0 w-8 !gap-0'
                : '!px-0 w-7 !gap-0'
          : '';
        return (
          <button
            key={opt.value}
            ref={(el) => {
              btnRefs.current[opt.value] = el;
            }}
            type="button"
            role="radio"
            aria-checked={active}
            aria-label={opt['aria-label'] || (fullLabel ? fullLabel + (hasBadge ? `，${opt.badge}` : '') : undefined) || (hasTextLabel ? undefined : opt.title)}
            tabIndex={tabIndex}
            disabled={opt.disabled}
            title={opt.title || fullLabel}
            onClick={() => !opt.disabled && onChange(opt.value)}
            className={`relative inline-flex shrink-0 cursor-pointer items-center justify-center rounded-[7px] hm-seg-option font-semibold whitespace-nowrap select-none outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-hm-focus disabled:cursor-not-allowed disabled:opacity-40 [&_svg]:shrink-0 ${itemSizeCls} ${iconOnlyCls} ${
              compact ? 'flex-1 min-w-max !px-1 !text-xs' : fill ? 'flex-1 min-w-0' : ''
            } ${scrollable ? 'snap-center' : ''}`}
          >
            {showInlineHighlight && (
              <span
                aria-hidden="true"
                className={`absolute inset-0 z-10 ${THUMB_SURFACE_CLS}`}
              />
            )}
            {!compact && opt.icon && <span className="relative z-20 flex items-center justify-center">{opt.icon}</span>}
            {hasTextLabel && (
              <span className={`relative z-20 ${fill ? 'truncate' : ''}`}>{compact ? opt.compactLabel : opt.label}</span>
            )}
            {hasBadge && compact && <span aria-hidden="true" className="absolute z-20 right-1 top-1 size-1.5 rounded-full bg-hm-negative" />}
            {hasBadge && !compact && (
              <span className="relative z-20 inline-flex items-center px-1.5 py-0.5 rounded-full bg-hm-negative/18 text-hm-error dark:text-[#FFB4AE] text-[10px] font-bold leading-none whitespace-nowrap tabular-nums">
                {opt.badge! > 99 ? '99+' : opt.badge}
              </span>
            )}
          </button>
        );
      })}
    </div>
  );

  if (scrollable) {
    return (
      <div
        ref={scrollRef}
        className={`hm-scroll-x max-w-full ${fill ? 'w-full' : 'inline-flex'} ${className}`}
      >
        {track}
      </div>
    );
  }

  return track;
}
