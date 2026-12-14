import { createContext, useMemo, useState, type ReactNode } from 'react';
import { GlobeDetailPanel } from './network/GlobeDetailPanel';
import { ChinaISPStage, type ChinaISPStageTrendPanelContext } from './ChinaISPStage';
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
  const renderDetails = (split?: ChinaISPStageTrendPanelContext) => (
    <GlobeDetailPanel split={split} onClose={onClose} heading={heading} focusRequest={focusRequest}>
      {panel}
    </GlobeDetailPanel>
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
