import { useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { ChevronDown, RotateCcw } from 'lucide-react';
import {
  canonicalGlobalTraceLink, globalTraceDefaultPort, globalTraceOptionsChanged,
  globalTraceProtocolAvailable, globalTraceTargetPort, validGlobalTracePort,
  type GlobalTraceCandidate, type GlobalTraceLink, type GlobalTraceNode, type GlobalTraceProtocol,
} from '../../utils/networkGlobalTrace';
import { formatFamilyLabel } from '../../utils/networkLabels';
import { SegmentedControl } from '../SegmentedControl';

interface Props {
  children: ReactNode;
  link: GlobalTraceLink;
  candidate?: GlobalTraceCandidate;
  nodes: ReadonlyMap<string, GlobalTraceNode>;
  centerId?: string;
  checked: boolean;
  readOnly: boolean;
  onChange: (link: GlobalTraceLink) => void;
}

const protocols: GlobalTraceProtocol[] = ['tcp', 'udp', 'icmp'];

export function GlobalTraceLinkEditor({ children, link, candidate, nodes, centerId, checked, readOnly, onChange }: Props) {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const row = useRef<HTMLDivElement>(null);
  const protocol = link.protocol ?? 'tcp';
  const custom = globalTraceOptionsChanged(link);
  const hasCenter = centerId === link.a || centerId === link.b;
  const first = centerId === link.b ? link.b : link.a;
  const second = first === link.a ? link.b : link.a;
  const peer = hasCenter && nodes.get(second);
  const targetPort = custom && peer && globalTraceTargetPort(link, peer);
  const name = (id: string) => nodes.get(id)?.name || id;
  const title = `${name(first)} ↔ ${name(second)} ${formatFamilyLabel(link.family)}`;
  const invalid = !validGlobalTracePort(link.a_port) || !validGlobalTracePort(link.b_port);
  const editable = !!(candidate?.from_a && candidate?.from_b);
  const available = protocols.filter(value => candidate && globalTraceProtocolAvailable(candidate, value));
  const hint = [
    candidate && !editable ? '控制面升级后可编辑' :
      available.length && available.length < protocols.length ? `仅支持 ${available.join('、').toUpperCase()}` : '',
    !checked && custom ? '勾选后保存' : '',
  ].filter(Boolean).join(' · ');

  useLayoutEffect(() => {
    if (open) row.current?.scrollIntoView({ block: 'nearest' });
  }, [open]);

  function portInput(id: string, label: string) {
    const field = id === link.a ? 'a_port' : 'b_port';
    const port = link[field];
    const automatic = globalTraceDefaultPort(nodes.get(id)?.[link.family]);
    const shortName = name(id).split(/\s*>+\s*/).at(-1)?.trim() || name(id);
    return (
      <label className="grid min-w-0 gap-1 text-[11px] text-[var(--hm-muted)]">
        <span className="truncate" title={name(id)}>{label} · {shortName}</span>
        <input type="number" inputMode="numeric" min={1} max={65535} step={1}
          className="hm-input min-w-0 w-full h-8 pl-2 font-mono text-xs tabular-nums aria-invalid:border-hm-negative disabled:cursor-not-allowed disabled:opacity-50 disabled:grayscale disabled:bg-slate-400/15 disabled:text-[var(--hm-muted)]"
          aria-label={`${name(id)} ${label}`} aria-invalid={!validGlobalTracePort(port)}
          placeholder={automatic ? `默认 ${automatic}` : '自动'} value={port || ''}
          disabled={readOnly || !editable || protocol === 'icmp'}
          onChange={(e) => onChange(canonicalGlobalTraceLink({ ...link, [field]: Number(e.target.value) }))} />
      </label>
    );
  }

  return (
    <div ref={row}>
      <div className="flex items-center">
        {children}
        <button type="button" aria-label={`${title} 的追踪设置`} aria-expanded={open} aria-controls={open ? panelId : undefined}
          title="追踪协议与端口" onClick={() => setOpen(!open)}
          className="mr-1 flex min-w-8 h-8 mobile:min-w-10 mobile:h-10 shrink-0 items-center justify-center gap-0.5 rounded-lg px-1 text-[var(--hm-muted)] hover:bg-hm-accent/10 hover:text-hm-accent focus-visible:ring-2 focus-visible:ring-hm-focus">
          {custom && (
            <span className={`font-mono text-[10px] ${invalid ? 'text-hm-error' : 'text-hm-accent'}`}>
              {protocol.toUpperCase()}{targetPort ? ` ${targetPort}` : ''}
            </span>
          )}
          <ChevronDown className={`size-4 motion-safe:transition-transform ${open ? 'rotate-180' : ''}`} />
        </button>
      </div>
      {open && (
        <div id={panelId} className="min-w-0 space-y-1.5 px-2.5 pb-2.5">
          <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-1">
            <SegmentedControl<GlobalTraceProtocol> fill size="xs" aria-label={`${title} 的 NextTrace 协议`}
              value={protocol} onChange={(value) => onChange(canonicalGlobalTraceLink({ ...link, protocol: value }))}
              options={protocols.map(value => {
                const supported = available.includes(value);
                const label = value.toUpperCase();
                return { value, label, disabled: readOnly || !editable || !supported, title: supported ? label : `当前链路不支持 ${label}` };
              })} />
            <button type="button" title="恢复默认" aria-label={`恢复 ${title} 的默认追踪设置`}
              className="grid size-7 shrink-0 place-items-center rounded-lg text-[var(--hm-muted)] hover:bg-hm-accent/10 hover:text-hm-accent disabled:opacity-40 focus-visible:ring-2 focus-visible:ring-hm-focus"
              disabled={readOnly || !editable || !custom}
              onClick={() => onChange({ ...link, protocol: 'tcp', a_port: 0, b_port: 0 })}>
              <RotateCcw className="size-3.5" />
            </button>
          </div>
          <div className="grid grid-cols-2 gap-2">
            {portInput(first, hasCenter ? '中心端口' : 'A 端口')}
            {portInput(second, hasCenter ? '对端端口' : 'B 端口')}
          </div>
          {invalid ? <p className="text-[11px] text-hm-error">端口请填 1–65535 的整数，留空使用默认值。</p>
            : hint && <p className="text-[11px] text-[var(--hm-muted)]">{hint}</p>}
        </div>
      )}
    </div>
  );
}
