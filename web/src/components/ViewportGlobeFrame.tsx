import { useLayoutEffect, useRef, type ReactNode } from 'react';

export const GLOBE_SPLIT_MIN_WIDTH = 1140;

/** Measure the globe's position in page layout. Scrolling the page must not resize the map. */
export function ViewportGlobeFrame({ className, children, inspecting = false }: {
  className?: string;
  inspecting?: boolean;
  children: ReactNode;
}) {
  const frameRef = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const frame = frameRef.current;
    if (!frame) return;
    const measure = () => {
      let top = frame.getBoundingClientRect().top + window.scrollY;
      for (let el = frame.parentElement; el && el !== document.scrollingElement; el = el.parentElement) {
        top += el.scrollTop;
      }
      const style = getComputedStyle(frame);
      const inset = parseFloat(style.paddingTop) + parseFloat(style.paddingBottom)
        + parseFloat(style.borderTopWidth) + parseFloat(style.borderBottomWidth);
      frame.style.setProperty('--hm-globe-page-offset', `${Math.ceil(top + inset)}px`);
    };
    const observer = new ResizeObserver(measure);
    const watchLayout = () => {
      observer.disconnect();
      for (let el: HTMLElement | null = frame; el && el !== document.body; el = el.parentElement) {
        observer.observe(el);
        for (let prev = el.previousElementSibling; prev; prev = prev.previousElementSibling) observer.observe(prev);
      }
      measure();
    };
    watchLayout();
    // A banner inserted above the map can move it without resizing its parent.
    const structure = new MutationObserver(watchLayout);
    for (let el = frame.parentElement; el && el !== document.body; el = el.parentElement) {
      structure.observe(el, { childList: true });
    }
    window.addEventListener('resize', measure);
    return () => {
      observer.disconnect();
      structure.disconnect();
      window.removeEventListener('resize', measure);
    };
  }, []);

  useLayoutEffect(() => {
    const frame = frameRef.current;
    if (inspecting && frame && frame.clientWidth >= GLOBE_SPLIT_MIN_WIDTH && frame.getBoundingClientRect().bottom > window.innerHeight) {
      const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
      frame.scrollIntoView({ behavior: reduced ? 'instant' : 'smooth', block: 'nearest' });
    }
  }, [inspecting]);

  return <div ref={frameRef} className={`hm-viewport-globe min-w-0 ${className ?? ''}`}>{children}</div>;
}
