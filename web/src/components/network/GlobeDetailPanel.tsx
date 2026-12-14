import { useEffect, useRef, type ReactNode } from 'react';
import { Activity, ChevronDown, X } from 'lucide-react';
import { ChinaISPTrendExpandButton, type ChinaISPStageTrendPanelContext } from '../ChinaISPStage';
import { useIsMobile, useIsShortLandscape } from '../../hooks/useMediaQuery';
import { useOverlayStackEntry } from '../ui/Sheet';

interface Props {
  heading?: ReactNode;
  focusRequest?: number | string;
  split: ChinaISPStageTrendPanelContext;
  china?: boolean;
  onClose: () => void;
  children: ReactNode;
}

/** 地球两侧共用的链路详情。展开与还原只改变容器宽度，保留当前轮次与滚动。 */
export function GlobeDetailPanel({ heading, focusRequest, split, onClose, china, children }: Props) {
  const closeLabel = china ? '关闭链路质量分析' : '关闭链路详情';
  const collapse = split.compact ? split.onCollapse : undefined;
  const mobile = useIsMobile();
  const landscape = useIsShortLandscape();
  useOverlayStackEntry({ open: split.compact, onClose: collapse ?? onClose, useHistory: mobile || landscape });
  const headerRef = useRef<HTMLElement>(null);
  const bodyRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (bodyRef.current) bodyRef.current.scrollTop = 0;
  }, [focusRequest]);

  useEffect(() => {
    if (!split.compact && !focusRequest) return;
    // 选择器关闭后只转移焦点，不移动页面或地球窗口。
    const frame = requestAnimationFrame(() => {
      const header = headerRef.current;
      if (!header || document.activeElement !== document.body) return;
      const endpoint = header.querySelector<HTMLButtonElement>('.hm-endpoint > button:not(:disabled)');
      (endpoint ?? header).focus({ preventScroll: true });
    });
    return () => cancelAnimationFrame(frame);
  }, [focusRequest, split.compact]);

  return (
    <>
      <header ref={headerRef} tabIndex={-1} className={`hm-observation-header flex shrink-0 items-center gap-1.5 border-b border-[var(--hm-border)] p-2 ${
        china ? '@max-[360px]:flex-wrap @max-[360px]:justify-end @max-[360px]:[&>.hm-observation-bar]:!basis-full' : ''
      }`}>
        {heading || <><Activity className="size-4 shrink-0 text-hm-accent" /><span className="mr-auto text-xs font-semibold">链路详情</span></>}
        {!split.compact && <ChinaISPTrendExpandButton {...split} />}
        {collapse && (
          <button type="button" aria-label="收起链路质量分析" title="收起详情，保留已选线路" onClick={collapse}
            className="grid size-8 shrink-0 place-items-center rounded-full hover:bg-black/5 dark:hover:bg-white/10">
            <ChevronDown className="size-4" />
          </button>
        )}
        <button type="button" aria-label={closeLabel} title={closeLabel} onClick={onClose}
          className="grid size-8 shrink-0 place-items-center rounded-full hover:bg-black/5 dark:hover:bg-white/10">
          <X className="size-4" />
        </button>
      </header>
      <div ref={bodyRef} className={'min-h-0 min-w-0 flex-1 overflow-y-auto overscroll-y-none p-2' + (china ? '' : ' [&_.hm-chart-frame]:max-h-[clamp(160px,calc(100cqh-200px),360px)]')}>
        {children}
      </div>
    </>
  );
}
