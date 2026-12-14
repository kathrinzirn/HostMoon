import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { ArrowLeftRight, ListTree, RefreshCw, Route, Settings2, Waypoints } from 'lucide-react';
import { apiFetch, fmtMs, fmtTime } from '../../api';
import { useMediaQuery } from '../../hooks/useMediaQuery';
import { useVisibilityRefresh } from '../../hooks/useVisibilityRefresh';
import { globalTraceInboundAddress, type GlobalTraceFamily, type GlobalTraceNode } from '../../utils/networkGlobalTrace';
import { formatFamilyLabel } from '../../utils/networkLabels';
import { buildTracePath } from '../../utils/networkTracePath';
import {
  compareTraceRound, traceEgressNotice, traceEndpointLabel, traceProtocolLabel, traceStatusText,
  type RouteHistory, type TraceDirection, type TraceLink, type TraceRound,
} from '../../utils/networkTraceHistory';
import { SegmentedControl } from '../SegmentedControl';
import { SelectDropdown } from '../SelectDropdown';
import { GlassButton } from '../ui/GlassPrimitives';
import { TracePathLane } from './TracePathLane';
import { Sheet } from '../ui/Sheet';

const GlobalTraceSettings = lazy(() => import('./GlobalTraceSettings').then(m => ({ default: m.GlobalTraceSettings })));

interface Props {
  sourceName: string;
  targetName: string;
  family: GlobalTraceFamily;
}

interface PublicRouteProps extends Props {
  publicSourceId: string;
  publicTargetId: string;
  onClose: () => void;
  onUnavailable?: () => void;
}

type GlobalRouteProps = Props & TraceLink & { familyPicker: ReactNode };

function EndpointNote({ node, family, port, protocol }: {
  node?: GlobalTraceNode; family: GlobalTraceFamily; port?: number; protocol?: RouteHistory['protocol'];
}) {
  const ep = node?.[family];
  if (!node || !ep) return null;
  if (family === 'ipv4' && ep.use_public_egress) {
    const source = ep.egress_source === 'control' ? '控制连接' : ep.egress_source === 'probe' ? '独立探测' : '';
    return (
      <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1 [overflow-wrap:anywhere]">
        <span className="font-semibold">{node.name}</span>
        <span className="text-hm-accent" title="追踪至公网出口，无法确认内网主机是否可达">当前公网出口</span>
        <span className="font-mono">
          {ep.egress ? traceEndpointLabel(ep.egress, port ?? ep.egress_port, protocol) : '采集时获取'}
        </span>
        {source && <span className="text-[var(--hm-muted)]">{source}</span>}
      </div>
    );
  }
  const host = globalTraceInboundAddress(ep.inbound) ?? '';
  const entry = protocol === 'icmp' || port ? traceEndpointLabel(host, port, protocol) : ep.inbound;
  if (ep.native_ipv6) return (
    <div className="text-[var(--hm-muted)] [overflow-wrap:anywhere]" title="入口与控制连接地址一致，可达性以终点响应为准">
      <strong>{node.name}</strong> · 原生 IPv6
    </div>
  );
  if (!(ep.nat || ep.mismatch || ep.private)) return null;
  return (
    <div className="flex flex-wrap gap-x-2 gap-y-1 text-[var(--hm-muted)] [overflow-wrap:anywhere]">
      <strong>{node.name}</strong>
      {ep.nat && <span title="NAT 节点的入口与出口可能不同">NAT</span>}
      {ep.mismatch && <span className="text-hm-warn">出入口 IP 不同</span>}
      <span title={ep.private ? '跨网追踪请核对映射地址和端口' : undefined}>
        {ep.private ? '当前内网入口' : '当前入口'} <span className="font-mono">{entry || '不可用'}</span>
      </span>
      <span title="控制端观测到的出口">出口 <span className="font-mono">{ep.egress || '未知'}</span></span>
    </div>
  );
}

function directionSummary(d: TraceDirection) {
  const rtt = d.final_rtt_ms > 0 ? ` · ${fmtMs(d.final_rtt_ms)}` : '';
  return d.hop_count > 0 ? `${d.hop_count} 跳${rtt}` : traceStatusText[d.status];
}

function Comparison({ round, visitor }: { round: TraceRound; visitor: boolean }) {
  const comparison = compareTraceRound(round);
  if (!round.reverse || (!visitor && !comparison)) return null;
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 px-1 text-xs tabular-nums" aria-label="同轮去回程对比">
      {visitor && <>
        <span className="font-medium text-hm-accent">去程 {directionSummary(round.forward)}</span>
        <span className="font-medium text-hm-ok">回程 {directionSummary(round.reverse)}</span>
      </>}
      {comparison && (
        <>
          {comparison.delta !== null && (
            <span title="回程 RTT 减去去程 RTT">RTT 差（回 − 去）{comparison.delta > 0 ? '+' : ''}{comparison.delta.toFixed(1)} ms</span>
          )}
          <span className="text-[var(--hm-muted)] [overflow-wrap:anywhere]" title="将回程按同一地理方向对齐后，仅比较可见 AS，缺失的跳点可能造成差异">
            {comparison.path}
          </span>
        </>
      )}
    </div>
  );
}

// 切换任一端或地址族时同步丢弃旧轮次、请求和操作状态，避免新标签短暂显示旧结果。
export function GlobalRoutePanel(props: GlobalRouteProps) {
  return <RouteHistoryView key={JSON.stringify([props.sourceHostId, props.targetHostId, props.family])} {...props} />;
}

// 每次打开都重新验证公开权限。管理端与游客端只复用展示，不缓存原始路由或把管理请求发往游客接口。
export function RouteHistoryDrawer(props: PublicRouteProps) {
  return <RouteHistoryView key={JSON.stringify([props.publicSourceId, props.publicTargetId])} {...props} />;
}

function RouteHistoryView(props: PublicRouteProps | GlobalRouteProps) {
  const { sourceName, targetName, family } = props;
  const visitor = 'publicSourceId' in props;
  const path = visitor
    ? `/api/public/network/traces?${new URLSearchParams({ source_public_id: props.publicSourceId, public_target_id: props.publicTargetId })}`
    : `/api/v1/network/traces/global?${new URLSearchParams({ source_host_id: props.sourceHostId, target_host_id: props.targetHostId, family })}`;
  const [history, setHistory] = useState<RouteHistory | null>(null);
  const [selectedAt, setSelectedAt] = useState('');
  const [direction, setDirection] = useState<'forward' | 'reverse'>('forward');
  const [configuring, setConfiguring] = useState(false);
  const [detail, setDetail] = useState(false);
  const [starting, setStarting] = useState(false);
  const [error, setError] = useState('');
  const [reload, setReload] = useState(0);
  const narrowScreen = useMediaQuery('(max-width: 899px)');
  const panel = useRef<HTMLElement>(null);
  const [narrowPanel, setNarrowPanel] = useState(true);
  // 地球分屏宽度独立于窗口。展开、还原时保留同一轮数据和用户选中的方向。
  useLayoutEffect(() => {
    const element = panel.current;
    if (!element) return;
    // 每侧至少为 IPv4 留出 304px、IPv6 留出 324px，长 IPv6 地址可在两行内显示。
    const minWidth = family === 'ipv6' ? 660 : 620;
    const measure = () => setNarrowPanel(element.clientWidth < minWidth);
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [family]);
  const compact = visitor ? narrowScreen : narrowPanel;
  const publicCallbacks = useRef(visitor ? props : null);
  publicCallbacks.current = visitor ? props : null;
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
          publicCallbacks.current?.onUnavailable?.();
          publicCallbacks.current?.onClose();
          return;
        }
        setError(visitor ? '公开路由暂不可用' : err.message || '读取路由失败');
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
  const selected = items.find(r => r.collected_at === selectedAt) || items[0];
  const busy = starting || history?.running;
  const { round, forward, reverse, maxRtt } = useMemo(() => {
    const forward = selected ? buildTracePath(selected.forward, visitor) : [];
    const reverse = selected?.reverse ? buildTracePath(selected.reverse, visitor) : [];
    // 游客分组、逐跳列表和 AS 对比复用同一组过滤后的跳点。
    const round = selected && {
      ...selected,
      forward: { ...selected.forward, hops: forward.flatMap(s => s.hops) },
      reverse: selected.reverse && { ...selected.reverse, hops: reverse.flatMap(s => s.hops) },
    };
    const maxRtt = Math.max(1, ...[...forward, ...reverse].flatMap(s => s.profile.map(p => p.ms ?? 0)));
    return { round, forward, reverse, maxRtt };
  }, [selected, visitor]);
  const both = !!round?.reverse;
  const currentMethod = traceProtocolLabel(history?.protocol);
  const recordedMethod = traceProtocolLabel(round?.forward.protocol);
  const actionTitle = `立即追踪 · ${currentMethod}`;
  const detailButton = round && (
    <button className="hm-route-action" type="button" onClick={() => setDetail(v => !v)} aria-pressed={detail}
      aria-label="逐跳明细" title={detail ? '返回路径概览' : '逐跳明细'}>
      {detail ? <Waypoints size={16} /> : <ListTree size={16} />}
    </button>
  );
  const refreshButton = (
    <button className="hm-route-action" type="button" onClick={refresh} disabled={starting} title="刷新路由" aria-label="刷新路由">
      <RefreshCw size={15} className={busy ? 'motion-safe:animate-spin' : ''} />
    </button>
  );
  const picker = round ? (
    <SelectDropdown
      title={`采集历史 · ${fmtTime(round.collected_at)} · ${recordedMethod}`} sheetTitle="采集历史" className="min-w-0 max-w-full"
      buttonClassName="!text-xs tabular-nums !px-2.5"
      value={round.collected_at} onChange={v => setSelectedAt(v === items[0].collected_at ? '' : v)}
      options={items.map((r, index) => ({
        value: r.collected_at,
        label: (traceProtocolLabel(r.forward.protocol) === 'TCP' ? '' : `${traceProtocolLabel(r.forward.protocol)} · `) +
          fmtTime(r.collected_at).replace(`${new Date().getFullYear()}/`, ''),
        sublabel: (index === 0 ? '最新 · ' : '') + (traceProtocolLabel(r.forward.protocol) === 'TCP' ? 'TCP · ' : '') + [directionSummary(r.forward), r.reverse && directionSummary(r.reverse)].filter(Boolean).join(' ↔ '),
      }))}
    />
  ) : null;
  const directionPicker = both && compact && (
    <SegmentedControl size="xs" aria-label="路由方向" value={direction} onChange={setDirection}
      options={[
        { value: 'forward', label: '去程' },
        { value: 'reverse', label: '回程' },
      ]} />
  );
  const egressNotice = traceEgressNotice(round, family);
  const content = (
    <>
      {error && <p role="alert" className="text-hm-error">{error}</p>}
      {!history && !error && <p role="status" className="p-6 text-center text-[var(--hm-muted)]">加载中…</p>}
      {history && (
        <>
          {!visitor && history.last_error && <p role="alert" className="text-hm-error">{history.last_error}</p>}
          {busy && <p role="status" className="sr-only">采集完成后自动刷新</p>}
          {!visitor && (detail || !round) && (
            <div className="space-y-1.5 px-1 text-[11px] leading-relaxed empty:hidden [overflow-wrap:anywhere]">
              {history.selected && (
                <p className="text-[var(--hm-muted)]">
                  {history.scheduled ? `每 ${history.interval_hours} 小时` : '仅手动'} · {currentMethod}
                  {history.protocol !== 'icmp' && (history.source_port || history.target_port) &&
                    ` · ${history.source_port ?? '—'} ↔ ${history.target_port ?? '—'}`}
                </p>
              )}
              <EndpointNote node={history.source} family={family} port={history.source_port} protocol={history.protocol} />
              <EndpointNote node={history.target} family={family} port={history.target_port} protocol={history.protocol} />
              {history.reason && <p className="text-[var(--hm-muted)]">{formatFamilyLabel(family)} · {history.reason}</p>}
              {history.warning && <p className="text-hm-warn">{history.warning}</p>}
            </div>
          )}
          {round ? (
            <>
              {detail && egressNotice && <p className="px-1 text-[11px] text-[var(--hm-muted)]">{egressNotice}</p>}
              {detail && <Comparison visitor={visitor} round={round} />}
              <div key={round.collected_at} className={`grid min-w-0 items-start gap-3 ${both && !compact ? 'grid-cols-2' : 'grid-cols-1'}`}>
                {(!compact || !both || direction === 'forward') && <TracePathLane stops={forward} detail={detail} maxRtt={maxRtt} label={both ? '去程' : '路由追踪'}
                  data={round.forward} from={sourceName} to={targetName} visitor={visitor} />}
                {round.reverse && (!compact || direction === 'reverse') && <TracePathLane stops={reverse} detail={detail} maxRtt={maxRtt} label="回程" data={round.reverse}
                  from={targetName} to={sourceName} visitor={visitor} reverse />}
              </div>
              {detail && visitor && (
                <p className="px-1 text-[11px] text-[var(--hm-muted)]">地址已脱敏。相同前缀可能属于不同跳点。</p>
              )}
            </>
          ) : !busy && (
            <div className="hm-card-subtle space-y-2 px-4 py-8 text-center text-[var(--hm-muted)]">
              <Route className="mx-auto size-6 opacity-60" />
              <p>暂无路由记录</p>
            </div>
          )}
        </>
      )}
    </>
  );
  if (visitor) return (
    <Sheet open onClose={props.onClose} variant="full" desktop="dialog" desktopMaxWidth={!both && round ? 'max-w-2xl' : 'max-w-6xl'}
      title={<span className="flex items-center gap-2"><Route className="size-4 text-hm-accent" />{both ? '双向路由追踪' : '逐跳路由'}</span>}
      subtitle={`${sourceName} ${both ? '↔' : '→'} ${targetName} · ${recordedMethod} · ${formatFamilyLabel(family)}`}
      bodyClassName="space-y-3 text-xs text-[var(--hm-text)]" headerActions={<div className="flex">{detailButton}{refreshButton}</div>}>
      <div className="flex flex-wrap items-center justify-between gap-2">{picker}{directionPicker}</div>
      {content}
    </Sheet>
  );

  return (
    <section ref={panel} aria-label="双向路由追踪" className="min-w-0 space-y-2.5 text-xs text-[var(--hm-text)]">
      <div className="hidden items-center justify-between gap-2 @max-[460px]/link:flex">
        {props.familyPicker}
        {directionPicker}
      </div>
      <div className="hm-route-tools">
        {picker}
        {refreshButton}
        {directionPicker && <div className="ml-1 @max-[460px]/link:hidden">{directionPicker}</div>}
        <div className="ml-auto flex shrink-0 items-center gap-0.5">
          {detailButton}
          {history?.can_configure && (
            <button type="button" className="hm-route-action" onClick={() => setConfiguring(true)}
              title="配置链路" aria-label="配置链路"><Settings2 size={16} /></button>
          )}
          {(history?.can_run || busy) && (
            <GlassButton className="hm-primary ml-1 !px-2.5" material="tinted" size="sm"
              title={actionTitle} aria-label={busy ? '采集中' : '立即追踪'}
              icon={<ArrowLeftRight />} iconPosition="start" disabled={busy} onClick={run}>
              <span className="@max-[338px]/link:hidden">
                {busy ? '采集中' : <>{currentMethod !== 'TCP' && <span className="@max-[530px]/link:hidden">{currentMethod} </span>}追踪</>}
              </span>
            </GlassButton>
          )}
        </div>
      </div>
      {content}
      {configuring && history?.can_configure && (
        <Sheet open onClose={() => setConfiguring(false)} variant="full" desktop="dialog" desktopMaxWidth="max-w-7xl"
          title="配置双向路由" subtitle={`${sourceName} ↔ ${targetName} · ${currentMethod} · ${formatFamilyLabel(family)}`}>
          <Suspense fallback={<p role="status" className="text-xs text-[var(--hm-muted)]">加载中…</p>}>
            <GlobalTraceSettings initialSourceId={props.sourceHostId} initialTargetId={props.targetHostId} initialFamily={family}
              onSaved={() => { setConfiguring(false); refresh(); }} />
          </Suspense>
        </Sheet>
      )}
    </section>
  );
}
