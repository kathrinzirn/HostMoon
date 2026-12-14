import { useId, useMemo, useState } from 'react';
import { ArrowDownLeft, ArrowUpRight, ChevronDown, CircleDashed, GitFork, Route } from 'lucide-react';
import { fmtMs } from '../../api';
import type { TracePathStop } from '../../utils/networkTracePath';
import { observedASPath, traceEndpointLabel, traceProtocolLabel, traceStatusText, type TraceDirection } from '../../utils/networkTraceHistory';
import './trace-path.css';

interface LaneProps {
  data: TraceDirection;
  stops: TracePathStop[];
  label: string;
  from: string;
  to: string;
  visitor: boolean;
  reverse?: boolean;
  detail: boolean;
  maxRtt: number;
}

function ttlText(stop: TracePathStop) {
  return stop.start === stop.end ? String(stop.start) : `${stop.start}–${stop.end}`;
}

// Each plotted value is the lowest observed mean RTT for one TTL. Never connect across a gap.
function RouteProfile({ stops, maxRtt, active }: { stops: TracePathStop[]; maxRtt: number; active?: TracePathStop }) {
  const gradientId = useId();
  const { points, lines } = useMemo(() => {
    const first = stops[0]?.start ?? 1;
    const span = Math.max(1, (stops.at(-1)?.end ?? first) - first);
    const points = stops.flatMap(s => s.profile).map(({ ttl, ms }) => ({
      ttl, ms, x: 4 + (ttl - first) / span * 292, y: ms === null ? 48 : 45 - ms / maxRtt * 39,
    }));
    const lines: (typeof points)[] = [];
    for (const point of points) {
      if (point.ms === null) continue;
      const run = lines.at(-1);
      if (run && run[run.length - 1].ttl + 1 === point.ttl) run.push(point);
      else lines.push([point]);
    }
    return { points, lines };
  }, [stops, maxRtt]);

  if (points.length < 2) return null;
  return (
    <div className="hm-route-profile" title="各跳平均 RTT · 多个地址取最低均值，空心点表示未响应">
      <svg viewBox="0 0 300 52" preserveAspectRatio="none" role="img" aria-label="逐跳 RTT">
        <defs>
          <linearGradient id={gradientId} x1="0" x2="0" y1="0" y2="1">
            <stop offset="0" stopColor="currentColor" stopOpacity=".18" />
            <stop offset="1" stopColor="currentColor" stopOpacity=".01" />
          </linearGradient>
        </defs>
        {lines.map(run => {
          if (run.length < 2) return null;
          const path = 'M' + run.map(p => `${p.x},${p.y}`).join(' L');
          return (
            <g key={run[0].ttl}>
              <path d={`${path} V52 H${run[0].x} Z`} fill={`url(#${gradientId})`} />
              <path d={path} vectorEffect="non-scaling-stroke" fill="none" stroke="currentColor"
                strokeWidth="1.65" strokeLinejoin="round" strokeLinecap="round" />
            </g>
          );
        })}
      </svg>
      {points.map(p => (
        <i key={p.ttl} aria-hidden="true" className={p.ms === null ? 'no-reply' : ''}
          data-active={active && p.ttl >= active.start && p.ttl <= active.end || undefined}
          title={`TTL ${p.ttl} · ${p.ms === null ? '未响应' : fmtMs(p.ms, true)}`}
          style={{ left: `${p.x / 3}%`, top: `${p.y / 52 * 100}%` }} />
      ))}
    </div>
  );
}

function HopDetails({ hops, visitor }: { hops: TracePathStop['hops']; visitor: boolean }) {
  return (
    <ol className="hm-route-hops">
      {hops.map((h, i) => (
        <li key={i}>
          <span className="font-mono text-[var(--hm-muted)]" title="TTL">{h.ttl}</span>
          <span className="min-w-0 [overflow-wrap:anywhere]">
            <span className="font-mono">{h.timeout ? '未响应' : h.ip || '地址已隐藏'}</span>
            {!h.timeout && (
              <span className="block text-[var(--hm-muted)]">
                {h.asn && <span className="mr-1.5 text-[var(--route-ink)]">AS{h.asn}</span>}
                {!visitor && [h.location, h.isp || h.org].filter(Boolean).join(' · ')}
                {!visitor && h.hostname && <span className="block">{h.hostname}</span>}
              </span>
            )}
          </span>
          <span className="text-right font-mono whitespace-nowrap" title="平均 RTT">
            {h.timeout ? '—' : fmtMs(h.rtt_ms, true)}
            <span className={`block ${h.loss_pct > 0 ? 'text-hm-warn' : 'text-[var(--hm-muted)]'}`} title="探针未响应率">
              {Number.isFinite(h.loss_pct) ? `${Math.round(h.loss_pct)}%` : '—'}
            </span>
          </span>
        </li>
      ))}
    </ol>
  );
}

export function TracePathLane({ data, stops, label, from, to, visitor, reverse, detail, maxRtt }: LaneProps) {
  const [active, setActive] = useState<number>();
  const responded = data.status === 'reached' || data.status === 'observed';
  const egress = data.used_public_egress;
  const status = egress && responded ? '出口有响应' : traceStatusText[data.status];
  const Icon = reverse ? ArrowDownLeft : ArrowUpRight;
  const path = detail ? observedASPath(data) : [];
  return (
    <section aria-label={label} className={`hm-route-lane ${reverse ? 'hm-route-back' : ''}`}>
      <div className="hm-route-head">
        <span className="hm-route-glyph" title={`${from} → ${to}`}><Icon size={16} strokeWidth={2.35} /></span>
        <strong className="text-[13px]">{label}</strong>
        {data.hop_count > 0 && <span className="text-[11px] text-[var(--hm-muted)]">{data.hop_count} 跳</span>}
        <div className="ml-auto flex min-w-0 items-center gap-1.5" title={status}>
          {egress && <span className="text-[11px] text-[var(--hm-muted)]" title="公网出口 · 内网主机可达性未知">出口</span>}
          {responded && data.final_rtt_ms > 0 ? (
            <span className="hm-route-ms" title={`${status} · 最低 RTT`} aria-label={`${status}，最低 RTT ${fmtMs(data.final_rtt_ms)}`}>
              {data.final_rtt_ms.toFixed(data.final_rtt_ms >= 100 ? 0 : 1)} <small>ms</small>
            </span>
          ) : responded ? <span className="text-[11px]">{egress ? '有响应' : status}</span>
            : <span className="inline-flex items-center gap-1 text-[11px] text-hm-warn"><CircleDashed size={13} />{data.status === 'partial' ? '部分响应' : status}</span>}
        </div>
      </div>
      {detail ? (
        <>
          <div className="space-y-1 px-3.5 pb-3 text-[11px] leading-relaxed text-[var(--hm-muted)] [overflow-wrap:anywhere]">
            <div className="font-medium text-[var(--hm-text)]">{from} → {to}</div>
            <div>{traceProtocolLabel(data.protocol)} · {status}{!visitor && data.target_addr && (
              <span className="font-mono"> · {egress ? '公网出口' : '入口'} {traceEndpointLabel(data.target_addr, data.target_port, data.protocol)}</span>
            )}</div>
            {path.length > 0 && <div className="text-[var(--route-ink)] font-mono">{path.join(' → ')}</div>}
            {!visitor && data.error && <p className="text-hm-warn">{data.error}</p>}
          </div>
          {!!data.hops?.length && <HopDetails hops={data.hops} visitor={visitor} />}
        </>
      ) : stops.length > 0 ? (
        <>
          <RouteProfile stops={stops} maxRtt={maxRtt} active={stops.find(s => s.start === active)} />
          <div className="hm-route-path">
            {stops.map(stop => (
              <details key={stop.start} onMouseEnter={() => setActive(stop.start)} onMouseLeave={() => setActive(undefined)}
                onFocus={() => setActive(stop.start)} onBlur={() => setActive(undefined)}>
                <summary title={`TTL ${ttlText(stop)} · 逐跳详情`}>
                  <span className={`hm-route-station is-${stop.kind}`} aria-hidden="true" />
                  <span className="sr-only">TTL {ttlText(stop)} </span>
                  <span className="min-w-0 flex items-center gap-1.5">
                    {stop.label && <span className={`truncate ${stop.kind === 'timeout' ? 'text-[var(--hm-muted)]' : 'font-medium'}`}>{stop.label}</span>}
                    {stop.asn && <span className={`truncate tabular-nums ${stop.label ? 'text-[11px] text-[var(--hm-muted)]' : 'font-medium'}`}>AS{stop.asn}</span>}
                    {stop.kind === 'timeout' && stop.end > stop.start && <span className="text-[11px] text-[var(--hm-muted)]">×{stop.end - stop.start + 1}</span>}
                    {stop.multiple && <GitFork className="shrink-0 text-[var(--hm-muted)]" size={12} aria-label="同一跳有多个响应" />}
                  </span>
                  <span className="inline-flex items-center gap-1.5 whitespace-nowrap text-[11.5px] text-[var(--hm-text-secondary)]">
                    {stop.loss !== null && <i className="size-1.5 rounded-full bg-[var(--hm-caution)]" title={`未响应率最高 ${Math.round(stop.loss)}%`} />}
                    {stop.rtt === null ? '—' : fmtMs(stop.rtt, true)}
                  </span>
                  <ChevronDown className="hm-route-more" size={12} />
                </summary>
                <HopDetails hops={stop.hops} visitor={visitor} />
              </details>
            ))}
          </div>
        </>
      ) : (
        <div className="grid min-h-28 place-items-center text-[var(--hm-muted)]">
          <Route aria-label="无跳点" className="size-7 opacity-40" />
        </div>
      )}
    </section>
  );
}
