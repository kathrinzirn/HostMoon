import type { ReactNode } from 'react';
import { Activity, X } from 'lucide-react';
import { ChinaISPStage, ChinaISPTrendExpandButton, type ChinaISPStageTrendPanelContext } from './ChinaISPStage';

interface GlobalGlobeStageProps {
  open: boolean;
  toolbar: ReactNode;
  heading?: ReactNode;
  onClose: () => void;
  panel: ReactNode;
  children: (insetRight: number, insetTop: number, controlsTop: number) => ReactNode;
}

export function GlobalGlobeStage({ open, toolbar, heading, onClose, panel, children }: GlobalGlobeStageProps) {
  const renderDetails = (split?: ChinaISPStageTrendPanelContext) => (
    <>
      <header className="flex shrink-0 items-center gap-2 border-b border-[var(--hm-border)] px-3 py-2">
        <Activity className="size-4 shrink-0 text-hm-accent" />
        <div className="mr-auto flex min-w-0 flex-wrap items-center gap-1.5 text-xs font-semibold">{heading || '链路详情'}</div>
        {split && <ChinaISPTrendExpandButton {...split} />}
        <button type="button" aria-label="关闭链路详情" onClick={onClose}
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
    <ChinaISPStage variant="global" splitActive={open} topOverlay={toolbar} bottomOverlay={null}
      renderGlobe={({ insetRight, controlsTopOffset }) => children(insetRight, controlsTopOffset, controlsTopOffset)}
      splitTrendPanel={panel && renderDetails}
      belowTrendPanel={panel && (
        <section aria-label="全球链路趋势面板" className="hm-card min-w-0">{renderDetails()}</section>
      )}
    />
  );
}
