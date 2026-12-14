import { SegmentedControl } from '../SegmentedControl';

interface LinkDetailTabsProps {
  view: 'latency' | 'bandwidth';
  chart: 'trend' | 'histogram';
  hasBandwidth: boolean;
  onViewChange: (view: 'latency' | 'bandwidth') => void;
  onChartChange: (chart: 'trend' | 'histogram') => void;
}

export function LinkDetailTabs({ view, chart, hasBandwidth, onViewChange, onChartChange }: LinkDetailTabsProps) {
  return (
    <SegmentedControl
      size="xs"
      aria-label="链路详情视图"
      value={hasBandwidth && view === 'bandwidth' ? 'bandwidth' : chart}
      onChange={next => {
        onViewChange(next === 'bandwidth' ? 'bandwidth' : 'latency');
        if (next !== 'bandwidth') onChartChange(next);
      }}
      options={[
        { value: 'trend', label: '延迟与丢包' },
        { value: 'histogram', label: '直方图' },
        ...(hasBandwidth ? [{ value: 'bandwidth' as const, label: '带宽测量' }] : []),
      ]}
    />
  );
}
