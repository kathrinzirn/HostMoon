import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { Globe, Grid3X3, Radio, SlidersHorizontal, Waypoints } from 'lucide-react';
import { SegmentedControl, type SegmentedOption } from '../SegmentedControl';

type NetworkTab = 'global' | 'china' | 'relay' | 'targets';

export function NetworkHeader({ host, tab, onChange, chinaCount, relayCount, children, onInteract }: {
  host: HTMLElement | null;
  tab: NetworkTab;
  onChange: (tab: NetworkTab) => void;
  chinaCount: number;
  relayCount: number;
  children: ReactNode;
  onInteract: () => void;
}) {
  const [width, setWidth] = useState(0);
  const [open, setOpen] = useState(false);
  const id = useId();
  const trigger = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (!host) return;
    const measure = () => setWidth(host.clientWidth);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(host);
    return () => observer.disconnect();
  }, [host]);
  const compact = width < 510;
  const inlineTools = width >= 870;
  useEffect(() => { setOpen(false); }, [tab, host, inlineTools]);
  useEffect(() => {
    if (!open || !host) return;
    const outside = (e: PointerEvent) => {
      if (e.target instanceof Element && !host.contains(e.target) &&
          !e.target.closest('[role="dialog"], [role="listbox"], [data-glass-popup]')) setOpen(false);
    };
    const escape = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented && e.target instanceof Node && host.contains(e.target)) {
        setOpen(false);
        trigger.current?.focus();
      }
    };
    document.addEventListener('pointerdown', outside);
    window.addEventListener('keydown', escape);
    return () => {
      document.removeEventListener('pointerdown', outside);
      window.removeEventListener('keydown', escape);
    };
  }, [open, host]);
  if (!host) return null;
  const china = `中国四网${chinaCount ? ` (${chinaCount})` : ''}`;
  const relay = `中继设置${relayCount ? ` (${relayCount})` : ''}`;
  const options: SegmentedOption<NetworkTab>[] = [
    { value: 'global', label: compact ? '全球' : '全球网测', 'aria-label': '全球网测', icon: compact ? undefined : <Globe /> },
    { value: 'china', label: compact ? '四网' : china, 'aria-label': china, icon: compact ? undefined : <Grid3X3 /> },
    { value: 'relay', label: compact ? '中继' : relay, 'aria-label': relay, icon: compact ? undefined : <Waypoints /> },
    { value: 'targets', label: compact ? '目标' : '探测目标', 'aria-label': '探测目标', icon: compact ? undefined : <Radio /> },
  ];
  return createPortal(
    <div className="relative flex items-center gap-1 md:gap-2 min-w-0" onPointerDownCapture={onInteract} onKeyDownCapture={onInteract}>
      {width < 185 ? (
        <select aria-label="网络分区" value={tab} onChange={event => onChange(event.target.value as NetworkTab)}
          className="hm-pill-btn min-w-0 max-w-full h-8 px-1.5 text-xs">
          {options.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
        </select>
      ) : (
        <SegmentedControl size={compact ? 'xs' : 'sm'} aria-label="网络分区" value={tab} onChange={onChange}
          className={compact ? '[&_button]:!px-1.5' : ''} options={options} />
      )}
      {!inlineTools && (
        <button ref={trigger} type="button" aria-label="网络工具" title="网络工具" aria-expanded={open} aria-controls={id}
          onClick={() => setOpen(v => !v)} className="hm-pill-btn grid size-8 shrink-0 place-items-center !p-0">
          <SlidersHorizontal className="size-3.5" />
        </button>
      )}
      <div id={id} hidden={!inlineTools && !open}
        className={inlineTools ? '' : 'absolute left-0 top-full z-40 mt-2 rounded-[14px] border border-[var(--hm-border)] bg-[var(--hm-surface-solid)] p-2 shadow-lg max-md:fixed max-md:inset-x-2 max-md:top-[var(--hm-sticky-top)] max-md:mt-0'}>
        {children}
      </div>
    </div>, host);
}
