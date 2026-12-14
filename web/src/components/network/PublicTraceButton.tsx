import { Route } from 'lucide-react';
import { SelectDropdown } from '../SelectDropdown';
import { GlassButton } from '../ui/GlassPrimitives';
import { formatProtocolFamilyTag } from '../../utils/networkLabels';

interface PublicTraceLine {
  key: string;
  label: string;
  protocol?: string;
  family?: string;
  onOpenRouteTrace?: () => void;
}

export function PublicTraceButton({ lines }: { lines: readonly PublicTraceLine[] }) {
  const available = lines.filter(line => line.onOpenRouteTrace);
  if (!available.length) return null;
  if (available.length === 1) {
    const line = available[0];
    const title = `查看 ${line.label} 的逐跳路由 · ${formatProtocolFamilyTag(line.protocol, line.family)}`;
    return (
      <GlassButton size="sm" icon={<Route />} iconPosition="start" className="text-hm-accent"
        title={title} aria-label={title} onClick={line.onOpenRouteTrace}>
        逐跳路由
      </GlassButton>
    );
  }
  return (
    <SelectDropdown value="" placeholder="逐跳路由" title="选择线路查看逐跳路由"
      buttonClassName="text-hm-accent [&_.opacity-55]:opacity-100"
      options={available.map(line => ({
        value: line.key, label: line.label, sublabel: formatProtocolFamilyTag(line.protocol, line.family),
      }))}
      onChange={key => available.find(line => line.key === key)?.onOpenRouteTrace?.()} />
  );
}
