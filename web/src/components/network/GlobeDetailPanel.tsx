import { useEffect, useRef, type ReactNode } from 'react';
import { Activity, X } from 'lucide-react';
import { ChinaISPTrendExpandButton, type ChinaISPStageTrendPanelContext } from '../ChinaISPStage';

interface Props {
  heading?: ReactNode;
  focusRequest?: number | string;
  split?: ChinaISPStageTrendPanelContext;
  china?: boolean;
  onClose: () => void;
  children: ReactNode;
}

/** 地球两侧共用的链路详情。展开与还原只改变容器宽度，保留当前轮次与滚动。 */
export function GlobeDetailPanel({ heading, focusRequest, split, onClose, china, children }: Props) {
  const closeLabel = china ? '关闭链路质量分析' : '关闭链路详情';
  const headerRef = useRef<HTMLElement>(null);
  const bodyRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!focusRequest) return;
    if (bodyRef.current) bodyRef.current.scrollTop = 0;
    // 懒加载占位可能还不足以滚动到标题处。内容撑开后补一次定位，用户开始操作即停止跟随。
    let observer: ResizeObserver | undefined;
    const controller = new AbortController();
    let frame = 0;
    const stop = () => {
      cancelAnimationFrame(frame);
      observer?.disconnect();
      controller.abort();
    };
    const reveal = () => {
      const header = headerRef.current;
      if (!header) return stop();
      const top = header.getBoundingClientRect().top;
      const split = header.closest('aside');
      const stage = header.closest('.hm-globe-window-body');
      const maxTop = Math.min(240, window.innerHeight * .35);
      if (top < 0 || top > maxTop) {
        (split ? stage : header)?.scrollIntoView({ block: 'start', behavior: 'instant' });
      }
      if (document.activeElement === document.body) {
        header.querySelector<HTMLButtonElement>('.hm-endpoint > button:not(:disabled)')?.focus({ preventScroll: true });
      }
      if (split || header.getBoundingClientRect().top <= maxTop) stop();
    };
    for (const event of ['pointerdown', 'wheel', 'keydown']) {
      window.addEventListener(event, stop, { passive: true, signal: controller.signal });
    }
    frame = requestAnimationFrame(() => {
      const card = headerRef.current?.closest('.hm-card');
      if (card) {
        observer = new ResizeObserver(reveal);
        observer.observe(card);
      }
      // 等待移动端选择器关闭和浏览器恢复滚动位置。
      frame = requestAnimationFrame(reveal);
    });
    return stop;
  }, [focusRequest]);
  return (
    <>
      <header ref={headerRef} className="hm-observation-header flex shrink-0 items-center gap-1.5 border-b border-[var(--hm-border)] p-2">
        {heading || <><Activity className="size-4 shrink-0 text-hm-accent" /><span className="mr-auto text-xs font-semibold">链路详情</span></>}
        {split && <ChinaISPTrendExpandButton {...split} />}
        <button type="button" aria-label={closeLabel} title={closeLabel} onClick={() => {
          const stage = !split && headerRef.current?.closest('.hm-globe-window-body');
          onClose();
          if (stage && stage.getBoundingClientRect().top < 0) stage.scrollIntoView({ block: 'start' });
        }}
          className="grid size-8 shrink-0 place-items-center rounded-full hover:bg-black/5 dark:hover:bg-white/10">
          <X className="size-4" />
        </button>
      </header>
      <div ref={bodyRef} className={split ? 'min-h-0 flex-1 overflow-y-auto overscroll-contain p-2' + (china ? '' : ' [&_.hm-chart-frame]:max-h-[clamp(160px,calc(100cqh-200px),360px)]') : 'min-w-0 p-2'}>
        {children}
      </div>
    </>
  );
}
