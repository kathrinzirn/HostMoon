import { useId, useMemo, useState } from 'react';
import { ArrowDownLeft, ArrowUpRight, ChevronDown, CircleDashed, GitFork, Route } from 'lucide-react';
import { fmtMs } from '../../api';
import { traceHopNetwork, traceProfilePoints, type TracePathStop } from '../../utils/networkTracePath';
import { hopTagClass, type HopTier } from '../../utils/networkColors';
import { observedASPath, traceEndpointLabel, traceProtocolLabel, traceStatusText, type TraceDirection } from '../../utils/networkTraceHistory';
import { TraceHopActions, TraceHopAddress } from './TraceHopActions';
import './trace-path.css';
import './trace-hop-actions.css';

interface LaneProps {
  data: TraceDirection;
  stops: TracePathStop[];
  label: string;
  from: string;
  to: string;
  visitor: boolean;
  reverse?: boolean;
  maxRtt: number;
  onOverridesChanged?: () => void;
}

function ttlText(stop: TracePathStop) {
  return stop.start === stop.end ? String(stop.start) : `${stop.start}–${stop.end}`;
}

const profileHint = '实心点为各跳实测 RTT（多地址取最低均值），空心点和虚线为线性预估，底部短线表示缺测';

function RouteProfile({ stops, maxRtt, active }: { stops: TracePathStop[]; maxRtt: number; active?: TracePathStop }) {
  const gradientId = useId();
  const { points, lines } = useMemo(() => {
    const profile = traceProfilePoints(stops);
    const first = profile[0]?.ttl ?? 1;
    const span = Math.max(1, (profile.at(-1)?.ttl ?? first) - first);
    const points = profile.map(({ ttl, ms, estimatedMs }) => {
      const value = ms ?? estimatedMs;
      const marker = ms !== null ? '' : estimatedMs !== undefined ? 'estimated' : 'no-reply';
      const reading = value === undefined ? '缺测' : (ms === null ? '预估 RTT ≈ ' : '') + fmtMs(value, true);
      return {
        ttl, ms, marker, title: `TTL ${ttl} · ${reading}`,
        x: 4 + (ttl - first) / span * 292,
        y: value === undefined ? 48 : 45 - value / maxRtt * 39,
      };
    });
    // 只有连续实测段绘制实线和渐变。相邻实测段之间单独画虚线。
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
    <div className="hm-route-profile" title={profileHint}>
      <svg viewBox="0 0 300 52" preserveAspectRatio="none" role="img" aria-label="逐跳 RTT" aria-description={profileHint}>
        <defs>
          <linearGradient id={gradientId} x1="0" x2="0" y1="0" y2="1">
            <stop offset="0" stopColor="currentColor" stopOpacity=".18" />
            <stop offset="1" stopColor="currentColor" stopOpacity=".01" />
          </linearGradient>
        </defs>
        {lines.slice(1).map((run, i) => {
          const from = lines[i].at(-1)!;
          const to = run[0];
          return <line key={to.ttl} x1={from.x} y1={from.y} x2={to.x} y2={to.y}
            vectorEffect="non-scaling-stroke" stroke="currentColor" strokeOpacity=".7"
            strokeWidth="1.3" strokeDasharray="3 3" strokeLinecap="round" />;
        })}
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
        <i key={p.ttl} aria-hidden="true" className={p.marker} title={p.title}
          data-active={active && p.ttl >= active.start && p.ttl <= active.end || undefined}
          style={{ left: `${p.x / 3}%`, top: `${p.y / 52 * 100}%` }} />
      ))}
    </div>
  );
}

function HopASN({ asn, tier }: { asn: string; tier?: HopTier }) {
  const name = tier === 'premium' ? 'Premium' : tier === 'direct' ? 'Direct' : '';
  return (
    <span className="hm-route-asn" data-tier={tier} title={name ? `AS${asn} · ${name}` : undefined}>
      AS{asn}{name && <span className="sr-only"> · {name}</span>}
    </span>
  );
}

function HopDetails({ hops, visitor, onOverridesChanged }: Pick<TracePathStop, 'hops'> & Pick<LaneProps, 'visitor' | 'onOverridesChanged'>) {
  return (
    <ol className="hm-route-hops">
      {hops.map((h, i) => {
        const { asn, tier } = traceHopNetwork(h, visitor);
        return (
          <li key={`${h.ttl}-${h.ip}-${i}`}>
            <span className="font-mono text-[var(--hm-muted)]" title="TTL">{h.ttl}</span>
            <span className="min-w-0 [overflow-wrap:anywhere]">
              {h.timeout ? <span aria-label="无回包">···</span>
                : !visitor && h.ip ? <TraceHopAddress ip={h.ip} />
                : <span className="font-mono">{h.ip || '地址已隐藏'}</span>}
              {!h.timeout && (
                <span className="mt-0.5 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[var(--hm-muted)]">
                  {asn && <HopASN asn={asn} tier={tier} />}
                  {!visitor && h.tag && h.tag !== asn && (
                    <span className={`rounded border px-1 font-mono text-[10.5px] ${hopTagClass(h.tag)}`}>{h.tag}</span>
                  )}
                  {!visitor && [...new Set([h.location, h.isp, h.org].filter(Boolean))].join(' · ')}
                  {!visitor && h.hostname && h.hostname !== h.ip && <span className="w-full">{h.hostname}</span>}
                </span>
              )}
            </span>
            <span className="text-right font-mono whitespace-nowrap" title="平均 RTT">
              {h.timeout ? '—' : fmtMs(h.rtt_ms, true)}
              <span className={`block ${h.loss_pct > 0 ? 'text-hm-warn' : 'text-[var(--hm-muted)]'}`} title="探针丢包率">
                {Number.isFinite(h.loss_pct) ? `${Math.round(h.loss_pct)}%` : '—'}
              </span>
            </span>
            {!visitor && !h.timeout && <TraceHopActions hop={h} onOverridesChanged={onOverridesChanged} />}
          </li>
        );
      })}
    </ol>
  );
}

export function TracePathLane({ data, stops, label, from, to, visitor, reverse, maxRtt, onOverridesChanged }: LaneProps) {
  const [active, setActive] = useState<number>();
  const responded = data.status === 'reached' || data.status === 'observed';
  const egress = data.used_public_egress;
  const status = egress && responded ? '出口有响应' : traceStatusText[data.status];
  const Icon = reverse ? ArrowDownLeft : ArrowUpRight;
  const endpoint = !visitor && data.target_addr
    ? traceEndpointLabel(data.target_addr, data.target_port, data.protocol) : '';
  const routeHint = [
    `${from} → ${to} · ${traceProtocolLabel(data.protocol)}`,
    endpoint && `${egress ? '公网出口' : '入口'} ${endpoint}`,
    observedASPath(data).join(' → '),
  ].filter(Boolean).join('\n');
  return (
    <section aria-label={label} className={`hm-route-lane ${reverse ? 'hm-route-back' : ''}`}>
      <div className="hm-route-head">
        <span className="hm-route-glyph" title={routeHint}><Icon size={16} strokeWidth={2.35} /></span>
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
      {!visitor && data.error && <p className="px-3.5 pb-2 text-[11px] text-hm-warn [overflow-wrap:anywhere]">{data.error}</p>}
      {stops.length > 0 ? (
        <>
          <RouteProfile stops={stops} maxRtt={maxRtt} active={stops.find(s => s.start === active)} />
          <div className="hm-route-path">
            {stops.map(stop => stop.kind === 'timeout' ? (
              <div key={stop.start} className="hm-route-gap" role="img"
                title={`TTL ${ttlText(stop)} · ${stop.profile.length} 跳无回包`}
                aria-label={`TTL ${ttlText(stop)}，${stop.profile.length} 跳无回包`}
                onMouseEnter={() => setActive(stop.start)} onMouseLeave={() => setActive(undefined)}>
                <span className="hm-route-gap-mark" aria-hidden="true" />
                {stop.profile.length > 1 && <span>{stop.profile.length} 跳</span>}
              </div>
            ) : (
              <details key={stop.start} onMouseEnter={() => setActive(stop.start)} onMouseLeave={() => setActive(undefined)}
                onFocus={() => setActive(stop.start)} onBlur={() => setActive(undefined)}>
                <summary title={`TTL ${ttlText(stop)} · 展开节点`}>
                  <span className={`hm-route-station is-${stop.kind}`} aria-hidden="true" />
                  <span className="sr-only">TTL {ttlText(stop)} </span>
                  <span className="min-w-0 flex items-center gap-1.5">
                    {stop.label && <span className="truncate font-medium">{stop.label}</span>}
                    {stop.asn && <HopASN asn={stop.asn} tier={stop.tier} />}
                    {stop.multiple && <GitFork className="shrink-0 text-[var(--hm-muted)]" size={12} aria-label="同一跳有多个响应" />}
                  </span>
                  <span className="inline-flex items-center gap-1.5 whitespace-nowrap text-[11.5px] text-[var(--hm-text-secondary)]">
                    {stop.loss !== null && <i className="size-1.5 rounded-full bg-[var(--hm-caution)]" title={`探针丢包率最高 ${Math.round(stop.loss)}%`} />}
                    {stop.rtt === null ? '—' : fmtMs(stop.rtt, true)}
                  </span>
                  <ChevronDown className="hm-route-more" size={12} />
                </summary>
                <HopDetails hops={stop.hops} visitor={visitor} onOverridesChanged={onOverridesChanged} />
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
