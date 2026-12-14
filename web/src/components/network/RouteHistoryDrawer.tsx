import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react';
import { ArrowLeftRight, ArrowRight, Clock3, RefreshCw, Route, Settings2 } from 'lucide-react';
import { apiFetch, fmtMs, fmtTime } from '../../api';
import { useMediaQuery } from '../../hooks/useMediaQuery';
import { useVisibilityRefresh } from '../../hooks/useVisibilityRefresh';
import type { GlobalTraceFamily, GlobalTraceNode } from '../../utils/networkGlobalTrace';
import { formatFamilyLabel } from '../../utils/networkLabels';
import {
  compareTraceRound, observedASPath, traceStatusText,
  type RouteHistory, type TraceDirection, type TraceRound,
} from '../../utils/networkTraceHistory';
import { SegmentedControl } from '../SegmentedControl';
import { SelectDropdown } from '../SelectDropdown';
import { GlassButton } from '../ui/GlassPrimitives';
import { StatusPill } from '../ui/GlassSurface';
import { Sheet } from '../ui/Sheet';

const GlobalTraceSettings = lazy(() => import('./GlobalTraceSettings').then(m => ({ default: m.GlobalTraceSettings })));

interface Props {
  sourceName: string;
  targetName: string;
  family: GlobalTraceFamily;
  onClose: () => void;
  onUnavailable?: () => void;
}

type RouteHistoryProps = Props & (
  { publicSourceId: string; publicTargetId: string } |
  { sourceHostId: string; targetHostId: string }
);

function EndpointNote({ node, family }: { node?: GlobalTraceNode; family: GlobalTraceFamily }) {
  const ep = node?.[family];
  if (!node || !ep) return null;
  if (ep.native_ipv6) return (
    <div className="hm-card-subtle px-3 py-2.5 text-xs [overflow-wrap:anywhere]">
      <strong>{node.name}</strong> · 使用原生 IPv6 入口，公网网卡地址与控制连接来源一致。实际可达性以终点响应为准。
    </div>
  );
  if (!(ep.nat || ep.mismatch || ep.private)) return null;
  return (
    <div className="hm-card-subtle space-y-1 px-3 py-2.5 text-xs [overflow-wrap:anywhere]">
      <div className="font-medium text-hm-warn">
        {node.name} · {ep.private ? '内网入口仅对能访问该内网的节点有效。跨网追踪请核对主机的映射地址和外网映射端口。' : ''}
        {ep.mismatch ? '入口与出口 IP 不同，往返路径可能不同。' : ep.nat ? 'NAT 节点的入口与出口 IP 可能不同。' : ''}
      </div>
      <div className="flex flex-wrap gap-x-4 gap-y-1 text-[var(--hm-muted)]">
        <span>当前入口 <span className="font-mono">{ep.inbound || '不可用'}</span></span>
        <span>控制端观测出口 <span className="font-mono">{ep.egress || '未知'}</span></span>
      </div>
    </div>
  );
}

function directionSummary(d: TraceDirection) {
  const rtt = d.final_rtt_ms > 0 ? ` · ${fmtMs(d.final_rtt_ms)}` : '';
  return d.hop_count > 0 ? `${d.hop_count} 跳${rtt}` : traceStatusText[d.status];
}

function Comparison({ round }: { round: TraceRound }) {
  const comparison = compareTraceRound(round);
  if (!round.reverse) return null;
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 px-1 text-xs tabular-nums" aria-label="同轮去回程对比">
      <span className="font-medium text-hm-accent">去程 {directionSummary(round.forward)}</span>
      <span className="font-medium text-hm-ok">回程 {directionSummary(round.reverse)}</span>
      {comparison && (
        <>
          {comparison.delta !== null && (
            <span>RTT 差（回程 − 去程） {comparison.delta > 0 ? '+' : ''}{comparison.delta.toFixed(1)} ms</span>
          )}
          <span className="text-[var(--hm-muted)] [overflow-wrap:anywhere]" title="将回程按同一地理方向对齐后，仅比较可见 AS，缺失的跳点可能造成差异">
            {comparison.path}
          </span>
        </>
      )}
    </div>
  );
}

function DirectionPanel({ data, label, from, to, visitor, reverse }: {
  data: TraceDirection; label: string; from: string; to: string; visitor: boolean; reverse?: boolean;
}) {
  const path = observedASPath(data);
  const hops = data.hops || [];
  const accent = reverse ? 'text-hm-ok' : 'text-hm-accent';
  const maxRtt = Math.max(1, ...hops.map(h => h.rtt_ms));
  const ok = data.status === 'reached' || data.status === 'observed';
  return (
    <section className="hm-card-subtle min-w-0 overflow-hidden text-xs [overflow-wrap:anywhere]" aria-label={label}>
      <div className="space-y-2 p-3.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <span className={`font-semibold ${accent}`}>{label}</span>
            <StatusPill tone={ok ? 'ok' : 'warn'}>{traceStatusText[data.status]}</StatusPill>
          </div>
          {data.hop_count > 0 && <span className="font-mono font-semibold tabular-nums">{directionSummary(data)}</span>}
        </div>
        <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1 font-medium">
          <span>{from}</span><ArrowRight className={`size-3.5 shrink-0 ${accent}`} /><span>{to}</span>
        </div>
        {!visitor && data.target_addr && (
          <div className="text-[11px] text-[var(--hm-muted)]">实测入口 <span className="font-mono">
            {data.target_addr.includes(':') ? `[${data.target_addr}]` : data.target_addr}:{data.target_port}
          </span></div>
        )}
        {path.length > 0 && (
          <div className={`font-mono text-[11px] leading-relaxed ${accent}`}>{path.join(' → ')}</div>
        )}
        {!visitor && data.error && <p className="text-hm-warn">{data.error}</p>}
        {data.status === 'partial' && <p className="text-[var(--hm-muted)]">中间节点有回应，未收到终点 TCP 响应。</p>}
      </div>
      {hops.length > 0 && (
        <table className="w-full table-fixed border-collapse text-left tabular-nums">
          <thead className="text-[10.5px] text-[var(--hm-muted)]">
            <tr className="border-y border-[var(--hm-border)]">
              <th className="w-10 py-2 pl-3 font-medium">TTL</th>
              <th className="font-medium">跳点 · ASN</th>
              <th className="w-[70px] text-right font-medium">平均 RTT</th>
              <th className="w-[56px] pr-3 text-right font-medium" title="本跳未响应的探针占比">未响应</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--hm-border)]">
            {hops.map((h, i) => (
              <tr key={i} className="hover:bg-hm-accent/5">
                <td className="py-2.5 pl-3 align-top font-mono text-[var(--hm-muted)]">{h.ttl}</td>
                <td className="min-w-0 py-2 pr-1">
                  {h.timeout ? <span className="text-[var(--hm-muted)]">* 无响应</span> : (
                    <>
                      <div className="break-all font-mono">{h.ip || '地址已隐藏'}</div>
                      <div className="flex flex-wrap items-center gap-x-1.5 text-[11px]">
                        {h.asn && <span className={accent}>AS{h.asn}</span>}
                        {!visitor && <span className="text-[var(--hm-muted)]">{[h.location, h.isp || h.org].filter(Boolean).join(' · ')}</span>}
                      </div>
                      {!visitor && h.hostname && <div className="text-[10px] text-[var(--hm-muted)]">{h.hostname}</div>}
                    </>
                  )}
                </td>
                <td className="py-2.5 text-right align-top font-mono text-[11px]">
                  {h.timeout ? '—' : fmtMs(h.rtt_ms, true)}
                  {!h.timeout && <div className={`mt-1 ml-auto h-0.5 rounded-full ${reverse ? 'bg-hm-ok/60' : 'bg-hm-accent/60'}`}
                    style={{ width: `${Math.max(2, (h.rtt_ms / maxRtt) * 100)}%` }} />}
                </td>
                <td className="py-2.5 pr-3 text-right align-top font-mono text-[11px] text-[var(--hm-muted)]">
                  {Math.round(h.loss_pct)}%
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

// 每次打开都重新验证公开权限。管理端与游客端只复用展示，不缓存原始路由或把管理请求发往游客接口。
export function RouteHistoryDrawer(props: RouteHistoryProps) {
  const { sourceName, targetName, family, onClose } = props;
  const visitor = 'publicSourceId' in props;
  const path = visitor
    ? `/api/public/network/traces?${new URLSearchParams({ source_public_id: props.publicSourceId, public_target_id: props.publicTargetId })}`
    : `/api/v1/network/traces/global?${new URLSearchParams({ source_host_id: props.sourceHostId, target_host_id: props.targetHostId, family })}`;
  const [history, setHistory] = useState<RouteHistory | null>(null);
  const [selectedAt, setSelectedAt] = useState('');
  const [direction, setDirection] = useState<'forward' | 'reverse'>('forward');
  const [configuring, setConfiguring] = useState(false);
  const [starting, setStarting] = useState(false);
  const [error, setError] = useState('');
  const [reload, setReload] = useState(0);
  const compact = useMediaQuery('(max-width: 899px)');
  const close = useRef(onClose);
  close.current = onClose;
  const unavailable = useRef(props.onUnavailable);
  unavailable.current = props.onUnavailable;
  const refresh = useCallback(() => setReload(value => value + 1), []);
  useVisibilityRefresh(refresh, 0);
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    let timer: number | undefined;
    async function load() {
      if (signal.aborted) return;
      if (document.hidden) return;
      let poll = 15000;
      try {
        const next = await apiFetch<RouteHistory>(path, { signal, cache: 'no-store', skipAuthRedirect: visitor });
        if (signal.aborted) return;
        setHistory(next);
        setError('');
        if (!visitor && next.running) poll = 2000;
      } catch (err: any) {
        if (signal.aborted) return;
        if (visitor || err.status === 403) setHistory(null);
        if (visitor && (err.status === 403 || err.status === 404)) {
          unavailable.current?.();
          close.current();
          return;
        }
        setError(visitor ? '暂时无法读取公开路由，请稍后重试。' : err.message || '读取路由失败');
      }
      if (!signal.aborted) timer = window.setTimeout(load, poll);
    }
    void load();
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [path, visitor, reload]);

  async function run() {
    if (visitor || !history?.can_run || starting || history.running) return;
    setStarting(true);
    setError('');
    try {
      await apiFetch('/api/v1/network/traces/global', {
        method: 'POST',
        body: JSON.stringify({ source_host_id: props.sourceHostId, target_host_id: props.targetHostId, family }),
      });
      setSelectedAt('');
      setHistory(old => old && { ...old, running: true, last_error: '' });
      refresh();
    } catch (err: any) {
      setError(err.message || '未能启动双向追踪');
    } finally {
      setStarting(false);
    }
  }

  const items = history?.items || [];
  const round = items.find(r => r.collected_at === selectedAt) || items[0];
  const busy = starting || history?.running;
  const both = !!round?.reverse;
  return (
    <Sheet open onClose={onClose} variant="full" desktop="dialog" desktopMaxWidth={visitor && !both && round ? 'max-w-2xl' : 'max-w-6xl'}
      title={<span className="flex items-center gap-2"><Route className="size-4 text-hm-accent" />{both || !visitor ? '双向路由追踪' : '逐跳路由'}</span>}
      subtitle={`${sourceName} ${both || !visitor ? '↔' : '→'} ${targetName} · TCP · ${formatFamilyLabel(family)}`}
      bodyClassName="space-y-3 text-xs text-[var(--hm-text)]"
      headerActions={<GlassButton size="sm" icon={<RefreshCw className={busy ? 'animate-spin' : ''} />} onClick={refresh}
        disabled={starting} title="刷新路由" aria-label="刷新路由" />}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        {items.length > 0 ? (
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <Clock3 className="size-3.5 shrink-0 text-[var(--hm-muted)]" />
            <SelectDropdown
              title="切换采集时间" sheetTitle="采集历史" className="min-w-0 max-w-full"
              value={round.collected_at} onChange={v => setSelectedAt(v === items[0].collected_at ? '' : v)}
              options={items.map((r, index) => ({
                value: r.collected_at, label: `${index === 0 ? '最新 · ' : ''}${fmtTime(r.collected_at)}`,
                sublabel: [directionSummary(r.forward), r.reverse && directionSummary(r.reverse)].filter(Boolean).join(' ↔ '),
              }))}
            />
          </div>
        ) : <span className="text-[var(--hm-muted)]">TCP · {formatFamilyLabel(family)}</span>}
        {!visitor && history && (
          <div className="flex flex-wrap items-center gap-2">
            {history.selected && <StatusPill tone="info">{history.scheduled ? `每 ${history.interval_hours} 小时` : '仅手动'}</StatusPill>}
            {history.can_configure && <GlassButton icon={<Settings2 />} iconPosition="start" size="sm"
              onClick={() => setConfiguring(v => !v)}>{configuring ? '返回路由' : '配置链路'}</GlassButton>}
            {!configuring && (history.can_run || busy) && <GlassButton className="hm-primary" material="tinted" size="sm"
              icon={<ArrowLeftRight />} iconPosition="start" disabled={busy} onClick={() => void run()}>
              {busy ? '采集中…' : '立即追踪'}
            </GlassButton>}
          </div>
        )}
      </div>
      {error && <p role="alert" className="text-hm-error">{error}</p>}
      {!history && !error && <p role="status" className="p-6 text-center text-[var(--hm-muted)]">正在读取路由…</p>}
      {configuring && !visitor && history?.can_configure ? (
        <Suspense fallback={<p>正在读取配置…</p>}>
          <GlobalTraceSettings initialSourceId={props.sourceHostId} initialTargetId={props.targetHostId} initialFamily={family}
            onSaved={() => { setConfiguring(false); refresh(); }} />
        </Suspense>
      ) : history && (
        <>
          {visitor ? (
            <p className="leading-relaxed text-[var(--hm-muted)]">
              公开视图仅显示 IPv4 前两段和 IPv6 前 32 位，已隐藏内网地址和主机名。相同前缀可能代表不同跳点。
            </p>
          ) : (
            <>
              <EndpointNote node={history.source} family={family} />
              <EndpointNote node={history.target} family={family} />
              {history.reason && <p className="text-[var(--hm-muted)]">{history.reason}</p>}
              {history.warning && <p className="text-hm-warn">{history.warning}</p>}
              {history.last_error && <p role="alert" className="text-hm-error">{history.last_error}</p>}
              {busy && <p role="status" className="text-hm-accent">两端正在独立采集，完成后会自动刷新。{round && '下方保留历史结果。'}</p>}
            </>
          )}
          {round ? (
            <>
              <Comparison round={round} />
              {both && compact && (
                <SegmentedControl fill aria-label="路由方向" value={direction} onChange={setDirection}
                  options={[{ value: 'forward', label: '去程' }, { value: 'reverse', label: '回程' }]} />
              )}
              <div className={`grid min-w-0 gap-3 ${both && !compact ? 'grid-cols-2' : 'grid-cols-1'}`}>
                {(!compact || !both || direction === 'forward') && <DirectionPanel label={both ? '去程' : '路由追踪'}
                  data={round.forward} from={sourceName} to={targetName} visitor={visitor} />}
                {round.reverse && (!compact || direction === 'reverse') && <DirectionPanel label="回程" data={round.reverse}
                  from={targetName} to={sourceName} visitor={visitor} reverse />}
              </div>
              <p className="leading-relaxed text-[var(--hm-muted)]">
                同一 TTL 可能有多个响应地址。星号代表本跳未响应，后续仍可到达。{both && '两端分别发起 TCP 追踪，RTT 是各自测得的往返时延。'}
              </p>
            </>
          ) : !busy && (
            <div className="hm-card-subtle space-y-2 px-4 py-8 text-center text-[var(--hm-muted)]">
              <Route className="mx-auto size-6 opacity-60" />
              <p>{!visitor && history.can_run ? '还没有记录。点击「立即追踪」采集首轮去程和回程。' : '这条链路暂无路由记录'}</p>
            </div>
          )}
        </>
      )}
    </Sheet>
  );
}
