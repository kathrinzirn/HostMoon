import { type ReactNode, type RefObject } from 'react';
import { Activity, ArrowRight, Route } from 'lucide-react';
import { ChinaISPTrendExportButton, type ChinaISPStageTrendPanelContext } from '../ChinaISPStage';
import { SelectDropdown } from '../SelectDropdown';
import { SegmentedControl } from '../SegmentedControl';
import type { SmokePingLineItem } from '../SmokePingChart';
import { GlobeDetailPanel } from './GlobeDetailPanel';
import { LinkDetailTabs } from './LinkDetailTabs';
import { Endpoint } from './ObservationBar';
import { formatFamilyLabel } from '../../utils/networkLabels';
import type { ChinaTraceTarget } from '../../utils/networkTraceHistory';

interface Props {
  split?: ChinaISPStageTrendPanelContext;
  stackedRef: RefObject<HTMLDivElement | null>;
  title: string;
  meta?: ReactNode;
  actions?: ReactNode;
  lines: SmokePingLineItem[];
  mode: 'smokeping' | 'overlay';
  onMode: (mode: 'smokeping' | 'overlay') => void;
  hidden?: ReadonlySet<string>;
  trace?: {
    current: ChinaTraceTarget;
    targets: ReadonlyMap<string, ChinaTraceTarget>;
    onSelect: (key: string) => void;
    panel: ReactNode;
  };
  chart?: 'trend' | 'histogram';
  onChart?: (chart: 'trend' | 'histogram') => void;
  onClose: () => void;
  onBack: () => void;
  children: ReactNode;
}

export function ChinaLinkPanel({
  split, stackedRef, title, meta, actions, lines, mode, onMode, trace, hidden, onClose, onBack, children, chart, onChart,
}: Props) {
  const available = lines.filter(l => l.onOpenRouteTrace && !(mode === 'overlay' && hidden?.has(l.key)));
  const single = lines.length === 1 ? lines[0] : undefined;
  const sourceName = trace?.current.sourceHostName || single?.sourceHostName;
  const targetName = trace ? trace.current.cityLabel + trace.current.isp : single?.targetName;
  const choices = available.map(l => ({
    value: l.key, label: l.targetName || l.label,
    sublabel: [l.sourceHostName, formatFamilyLabel(l.family), l.protocol.toUpperCase()].filter(Boolean).join(' · '),
  }));
  const onChoice = (key: string) => available.find(l => l.key === key)?.onOpenRouteTrace?.();
  const destinations = new Map<string, ChinaTraceTarget>();
  if (trace) {
    for (const route of trace.targets.values()) {
      if (route.protocol !== trace.current.protocol || (route.lineKey !== trace.current.lineKey &&
          mode === 'overlay' && hidden?.has(route.lineKey))) continue;
      const group = JSON.stringify([route.sourceHostId, route.iata, route.isp]);
      if (!destinations.has(group) || route.family === trace.current.family) destinations.set(group, route);
    }
  }
  const options = Array.from(destinations.values(), row => ({
    value: row.lineKey, label: row.cityLabel + row.isp, group: row.sourceHostName,
    sublabel: row.iata + ' · ' + formatFamilyLabel(row.family),
  }));
  const openRoute = () => available.at(-1)?.onOpenRouteTrace?.();
  const heading = <>
    {sourceName && targetName ? (
      <div className="hm-observation-bar mr-auto" role="group" aria-label="观测链路">
        <div className="hm-endpoint min-w-0 px-1" title={sourceName}>
          <Endpoint source name={sourceName} placeholder="观测源" />
        </div>
        <span className="hm-swap-endpoints"><ArrowRight size={16} /></span>
        {trace && options.length > 1 ? (
          <SelectDropdown searchable className="hm-endpoint" value={trace.current.lineKey}
            aria-label="切换四网路由" sheetTitle="切换四网路由" options={options} onChange={trace.onSelect}
            menuClassName="!min-w-[min(280px,calc(100vw-24px))]"
            triggerLabel={<Endpoint name={targetName} placeholder="目标" />} />
        ) : <div className="hm-endpoint min-w-0 px-1" title={targetName}><Endpoint name={targetName} placeholder="目标" /></div>}
      </div>
    ) : <div className="flex flex-1 gap-1.5 items-center min-w-0">
      <Activity className="size-4 shrink-0 text-hm-accent" /><span className="truncate text-xs font-semibold">{title}</span>
    </div>}
    {!trace && available.length > 1 && (
      <SelectDropdown className="hm-trace-menu" title="选择四网路由" aria-label="选择四网路由" sheetTitle="选择四网路由"
        menuClassName="!min-w-[min(280px,calc(100vw-24px))]" align="right" value="" options={choices} onChange={onChoice}
        triggerLabel={<><Route size={14} />MTR</>} />
    )}
    {!trace && available.length === 1 && (
      <button type="button" className="hm-trace-shortcut" aria-label="查看当前链路的 MTR 历史" title="查看路由历史"
        onClick={openRoute}><Route size={14} />MTR</button>
    )}
    {!trace && <ChinaISPTrendExportButton title={title} />}
  </>;
  const body = (
    <GlobeDetailPanel heading={heading} split={split} onClose={onClose} china focusRequest={trace?.current.lineKey}>
      <div className="@container/link space-y-3">
        <div className={trace ? 'hm-route-layout' : 'flex flex-wrap items-center justify-between gap-2'}>
          {(lines.length > 0 || trace) && (
            <LinkDetailTabs view={trace ? 'trace' : 'latency'} hasTrace={!!trace || !!available.length} singleDirection
              chart={chart ?? 'trend'} hasHistogram={!!onChart}
              onViewChange={v => v === 'trace' ? openRoute() : onBack()} onChartChange={v => onChart?.(v)} />
          )}
          {trace ? trace.panel : lines.length > 0 && chart !== 'histogram' && (
            <SegmentedControl size="xs" aria-label="趋势显示模式" value={mode} onChange={onMode}
              options={[{ value: 'smokeping', label: '烟雾分图' }, { value: 'overlay', label: '叠加折线' }]} />
          )}
        </div>
        {!trace && <>
          <div className="flex flex-wrap gap-2 items-center empty:hidden">{meta}{actions}</div>
          {children}
        </>}
      </div>
    </GlobeDetailPanel>
  );
  return split ? body : (
    <div ref={stackedRef} role="region" aria-label="链路质量分析面板" data-export-trend-root="" className="hm-card min-w-0 hm-china-details">
      {body}
    </div>
  );
}
