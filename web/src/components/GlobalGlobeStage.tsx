import { createContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { Activity, X } from 'lucide-react';
import { ChinaISPStage, ChinaISPTrendExpandButton, type ChinaISPStageTrendPanelContext } from './ChinaISPStage';
import type { GlobeContinentRegionKey } from '../utils/globeMath';

interface GlobeView {
  backbone: boolean;
  regions: GlobeContinentRegionKey[];
}

/** 只在当前地球窗口内共享已绘制的大区和拓扑类型。 */
export const GlobeViewContext = createContext<{
  view: GlobeView | null;
  setView: (view: GlobeView) => void;
} | null>(null);

interface GlobalGlobeStageProps {
  open: boolean;
  toolbar: ReactNode;
  heading?: ReactNode;
  focusRequest?: number;
  onClose: () => void;
  panel: ReactNode;
  children: (insetRight: number, insetTop: number, controlsTop: number) => ReactNode;
}

export function GlobalGlobeStage({ open, toolbar, heading, focusRequest, onClose, panel, children }: GlobalGlobeStageProps) {
  const [view, setView] = useState<GlobeView | null>(null);
  const context = useMemo(() => ({ view, setView }), [view]);
  const headerRef = useRef<HTMLElement>(null);
  useEffect(() => {
    if (!open || !focusRequest) return;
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
      const card = headerRef.current?.closest('section.hm-card');
      if (card) {
        observer = new ResizeObserver(reveal);
        observer.observe(card);
      }
      // 等待移动端选择器关闭和浏览器恢复滚动位置。
      frame = requestAnimationFrame(reveal);
    });
    return stop;
  }, [open, focusRequest]);
  const renderDetails = (split?: ChinaISPStageTrendPanelContext) => (
    <>
      <header ref={headerRef} className="hm-observation-header flex shrink-0 items-center gap-1.5 border-b border-[var(--hm-border)] p-2">
        {heading || <><Activity className="size-4 shrink-0 text-hm-accent" /><span className="mr-auto text-xs font-semibold">链路详情</span></>}
        {split && <ChinaISPTrendExpandButton {...split} />}
        <button type="button" aria-label="关闭链路详情" title="关闭链路详情" onClick={() => {
          const stage = !split && headerRef.current?.closest('.hm-globe-window-body');
          onClose();
          if (stage && stage.getBoundingClientRect().top < 0) stage.scrollIntoView({ block: 'start' });
        }}
          className="grid size-8 shrink-0 place-items-center rounded-full hover:bg-black/5 dark:hover:bg-white/10">
          <X className="size-4" />
        </button>
      </header>
      <div className={split ? 'min-h-0 flex-1 overflow-y-auto overscroll-contain p-2 [&_.hm-chart-frame]:max-h-[clamp(160px,calc(100cqh-200px),360px)]' : 'min-w-0 p-2'}>
        {panel}
      </div>
    </>
  );

  return (
    <GlobeViewContext.Provider value={context}>
      <ChinaISPStage variant="global" splitActive={open} topOverlay={toolbar} bottomOverlay={null}
        renderGlobe={({ insetRight, controlsTopOffset }) => children(insetRight, controlsTopOffset, controlsTopOffset)}
        splitTrendPanel={panel && renderDetails}
        belowTrendPanel={panel && (
          <section aria-label="全球链路趋势面板" className="hm-card min-w-0">{renderDetails()}</section>
        )}
      />
    </GlobeViewContext.Provider>
  );
}
