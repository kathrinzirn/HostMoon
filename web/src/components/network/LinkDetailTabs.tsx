import { SegmentedControl } from '../SegmentedControl';

export type LinkDetailView = 'latency' | 'trace' | 'bandwidth';

interface LinkDetailTabsProps {
  view: LinkDetailView;
  chart: 'trend' | 'histogram';
  hasTrace: boolean;
  hasBandwidth?: boolean;
  hasHistogram?: boolean;
  singleDirection?: boolean;
  onViewChange: (view: LinkDetailView) => void;
  onChartChange: (chart: 'trend' | 'histogram') => void;
}

export function LinkDetailTabs({ view, chart, hasTrace, hasBandwidth, singleDirection, hasHistogram = true, onViewChange, onChartChange }: LinkDetailTabsProps) {
  return (
    <SegmentedControl
      size="xs"
      scrollable
      className={hasTrace ? '@max-[460px]/link:w-full @max-[460px]/link:[&_.hm-seg-track]:w-full @max-[460px]/link:[&_.hm-seg-option]:grow @max-[315px]/link:[&_.hm-seg-option]:!px-1.5' : ''}
      aria-label="链路详情视图"
      value={view === 'latency' ? chart : view}
      onChange={next => {
        if (next === 'trace' || next === 'bandwidth') return onViewChange(next);
        onViewChange('latency');
        onChartChange(next);
      }}
      options={[
        { value: 'trend', label: '延迟与丢包' },
        ...(hasHistogram ? [{ value: 'histogram' as const, label: '直方图' }] : []),
        ...(hasTrace ? [{ value: 'trace' as const, label: singleDirection ? '路由追踪' : '双向路由' }] : []),
        ...(hasBandwidth ? [{ value: 'bandwidth' as const, label: '带宽测量' }] : []),
      ]}
    />
  );
}
