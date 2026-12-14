import { lazy, Suspense, useId, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { ArrowLeftRight, CalendarDays, ChevronDown, Copy, RefreshCw, Route, Settings2 } from 'lucide-react';
import { apiFetch, fmtMs, fmtTime } from '../../api';
import { useNetworkTraceHistory } from '../../hooks/useNetworkTraceHistory';
import { monthOf, traceCalendar, type CalendarEntry } from '../../utils/networkTraceCalendar';
import { formatFullRoutePath, routeBadgeClass } from '../../utils/networkColors';
import { ChangeSummary, RouteCalendar } from './RouteCalendar';
import { globalTraceInboundAddress, type GlobalTraceFamily, type GlobalTraceNode } from '../../utils/networkGlobalTrace';
import { formatFamilyLabel } from '../../utils/networkLabels';
import { buildTracePath } from '../../utils/networkTracePath';
import {
  compareTraceRound, traceEgressNotice, traceEndpointLabel, traceProtocolLabel, traceStatusText,
  recallTraceCursor, type TraceRound, type NetTraceRecordItem, type TraceCursor, type RouteHistory, type TraceDirection, type TraceLink,
} from '../../utils/networkTraceHistory';
import { SegmentedControl } from '../SegmentedControl';
import { copyWithToast } from '../ui/GlassSurface';
import { GlassButton } from '../ui/GlassPrimitives';
import { TracePathLane } from './TracePathLane';
import { Sheet } from '../ui/Sheet';

const GlobalTraceSettings = lazy(() => import('./GlobalTraceSettings').then(m => ({ default: m.GlobalTraceSettings })));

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

interface BaseProps {
  sourceName: string;
  targetName: string;
  family: GlobalTraceFamily;
  familyPicker?: ReactNode;
  cursor?: TraceCursor | null;
  onCursorChange?: (cursor: TraceCursor) => void;
}

type Props = BaseProps & (
  | { kind: 'public'; publicSourceId: string; publicTargetId: string; publicPeerId?: string; onUnavailable: () => void }
  | { kind: 'global'; recorded: boolean; refreshOverview: () => void } & TraceLink
  | { kind: 'china'; sourceHostId: string; iata: string; isp: string; onTraceUpdated: (record?: NetTraceRecordItem) => void }
);

function routeQuery(props: Props) {
  const family = props.family;
  if (props.kind === 'public') return {
    path: '/api/public/network/traces?' + new URLSearchParams({ source_public_id: props.publicSourceId, public_target_id: props.publicTargetId }),
    link: { sourceHostId: props.publicSourceId, targetHostId: props.publicPeerId || props.publicTargetId, family },
  };
  const sourceHostId = props.sourceHostId;
  if (props.kind === 'china') return {
    path: '/api/v1/network/traces/history?' + new URLSearchParams({ source_host_id: sourceHostId, iata: props.iata, isp: props.isp, family }),
    link: { sourceHostId, targetHostId: props.iata + '|' + props.isp, family },
  };
  return {
    path: '/api/v1/network/traces/global?' + new URLSearchParams({ source_host_id: sourceHostId, target_host_id: props.targetHostId, family }),
    link: { sourceHostId, targetHostId: props.targetHostId, family },
  };
}

// 所有入口使用同一面板。更换端点或协议栈时停止旧请求，绝不跨授权域保留跳点。
export function RouteHistoryPanel(props: Props) {
  const { path, link } = routeQuery(props);
  return <RouteHistoryView key={path} path={path} link={link} props={props} />;
}

function copyRoute(round: TraceRound, source: string, target: string, family: GlobalTraceFamily) {
  const lines = [fmtTime(round.collected_at) + ' · ' + formatFamilyLabel(family)];
  const append = (dir: TraceDirection, from: string, to: string) => {
    lines.push([from + ' → ' + to, traceProtocolLabel(dir.protocol), round.china?.route_label || traceStatusText[dir.status]].join(' · '));
    for (const hop of dir.hops ?? []) {
      const loc = [hop.location, hop.geo_override_iata && '[标定 ' + hop.geo_override_iata + ']'].filter(Boolean).join(' ');
      lines.push(String(hop.ttl).padStart(2, ' ') + '  ' + (hop.timeout ? '*' : [
        hop.ip, hop.asn && 'AS' + hop.asn.replace(/^AS/i, ''), hop.tag, loc, hop.isp, hop.org, fmtMs(hop.rtt_ms),
      ].filter(Boolean).join('  ')));
    }
  };
  append(round.forward, source, target);
  if (round.reverse) append(round.reverse, target, source);
  void copyWithToast(lines.join('\n'), '已复制完整路由追踪结果');
}

function ChinaRouteNote({ record }: { record: NetTraceRecordItem }) {
  const path = formatFullRoutePath(record.route_path, record.route_signature, record.route_label);
  const marked = record.hops?.filter(h => h.geo_overridden && !h.timeout).length || 0;
  return (
    <details className="hm-china-route-note">
      <summary>
        <ChevronDown size={13} />
        {record.success && record.route_label && (
          <span className={'rounded-md border px-2 py-0.5 text-[11px] font-semibold ' + routeBadgeClass(record.route_label, record.route_tier)}>
            {record.route_label}
          </span>
        )}
        <span className="truncate" title={path || record.route_detail}>
          {(path && path !== record.route_label && path) || record.route_detail || '线路详情'}
        </span>
        {marked > 0 && <span className="shrink-0 text-hm-warn">{marked} 处标定</span>}
      </summary>
      <div className="space-y-1 px-3 pt-1 pb-2 [overflow-wrap:anywhere]">
        <div>{record.route_detail}</div>
        {path && path !== record.route_label && <div>{path}</div>}
        <div className="font-mono">{[record.target_addr, record.resolved_ip].filter(Boolean).join(' → ')}</div>
        <div className="font-mono">{record.asn_path?.join(' → ')}</div>
      </div>
    </details>
  );
}

function RouteHistoryView({ path, link, props }: { path: string; link: TraceLink; props: Props }) {
  const { sourceName, targetName, family } = props;
  const visitor = props.kind === 'public';
  const global = props.kind === 'global';
  const saved = recallTraceCursor(link, props.cursor);
  const [selection, setSelection] = useState(() => ({ when: saved?.selectedAt ?? '', key: saved?.roundKey ?? '' }));
  const [direction, setDirection] = useState<'forward' | 'reverse'>(saved?.direction ?? 'forward');
  const [month, setMonth] = useState(saved?.month ?? '');
  const [configuring, setConfiguring] = useState(false);
  const [starting, setStarting] = useState(false);
  const [runError, setRunError] = useState('');
  const calendarId = useId();
  const calendarButton = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLElement>(null);
  const [compact, setCompact] = useState(true);
  const remember = props.onCursorChange;
  const { sourceHostId, targetHostId } = link;
  useEffect(() => {
    remember?.({ sourceHostId, targetHostId, family, direction, selectedAt: selection.when, roundKey: selection.key, month });
  }, [remember, sourceHostId, targetHostId, family, direction, selection, month]);
  const wantedMonth = [month, selection.when && monthOf(selection.when)].filter(Boolean).sort()[0] || '';
  const { history, error, pageError, refresh, retryPage, loading, paging, accepted, afterRun } = useNetworkTraceHistory(
    props.kind, path, wantedMonth, visitor ? props.onUnavailable : undefined,
  );
  const entries = useMemo(() => traceCalendar(history?.items ?? [], visitor), [history?.items, visitor]);
  const selected = selection.when
    ? entries.find(e => selection.key ? e.key === selection.key : e.round.collected_at === selection.when) : entries[0];
  const hasHistory = !!entries.length;
  const refreshOverview = global && history && hasHistory !== props.recorded ? props.refreshOverview : undefined;
  useEffect(() => { refreshOverview?.(); }, [refreshOverview]);

  useLayoutEffect(() => {
    const el = panel.current;
    if (!el) return;
    const measure = () => setCompact(el.clientWidth < (family === 'ipv6' ? 660 : 620));
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, [family]);

  const pick = (entry: CalendarEntry) => {
    setMonth(entry.day.slice(0, 7));
    setSelection(entry === entries[0] ? { key: '', when: '' } : { key: entry.key, when: entry.round.collected_at });
  };
  const closeCalendar = () => {
    setMonth('');
    calendarButton.current?.focus({ preventScroll: true });
  };
  const busy = starting || accepted || history?.running;
  const { round, forward, reverse, maxRtt } = useMemo(() => {
    const row = selected?.round;
    const forward = row ? buildTracePath(row.forward, visitor) : [];
    const reverse = row?.reverse ? buildTracePath(row.reverse, visitor) : [];
    const round = row && {
      ...row,
      forward: { ...row.forward, hops: forward.flatMap(s => s.hops) },
      reverse: row.reverse && { ...row.reverse, hops: reverse.flatMap(s => s.hops) },
    };
    const maxRtt = Math.max(1, ...[...forward, ...reverse].flatMap(s => s.profile.map(p => p.ms ?? 0)));
    return { round, forward, reverse, maxRtt };
  }, [selected, visitor]);
  const both = !!round?.reverse;
  const currentMethod = traceProtocolLabel(history?.protocol);
  const recordedMethod = traceProtocolLabel(round?.forward.protocol);
  const comparison = round && compareTraceRound(round);
  const historyHint = [
    round && fmtTime(round.collected_at) + ' · ' + recordedMethod,
    comparison?.delta != null && '回程 − 去程 ' + (comparison.delta > 0 ? '+' : '') + comparison.delta.toFixed(1) + ' ms',
    comparison?.path, traceEgressNotice(round, family),
  ].filter(Boolean).join('\n');
  async function run() {
    if (visitor || !history?.can_run || busy) return;
    setStarting(true);
    setRunError('');
    try {
      if (props.kind === 'china') {
        const result = await apiFetch<{ record: NetTraceRecordItem }>('/api/v1/network/traces/run', {
          method: 'POST', body: JSON.stringify({ source_host_id: sourceHostId, iata: props.iata, isp: props.isp, family }),
        });
        if (!result.record?.id) throw new Error(result.record?.error || '本次追踪未生成历史记录');
        props.onTraceUpdated(result.record);
      } else {
        await apiFetch('/api/v1/network/traces/global', {
          method: 'POST', body: JSON.stringify({ source_host_id: sourceHostId, target_host_id: targetHostId, family }),
        });
      }
      setSelection({ key: '', when: '' });
      setMonth('');
      afterRun();
    } catch (err: any) {
      setRunError(err.message || '未能启动路由追踪');
    } finally {
      setStarting(false);
    }
  }
  const overridesChanged = !visitor && history?.can_edit_geo ? () => {
    refresh();
    if (props.kind === 'china') props.onTraceUpdated();
  } : undefined;
  return (
    <>
      <div className="hm-route-time">
        {selected && (
          <button type="button" ref={calendarButton} className="hm-route-round" title={historyHint}
            aria-label="历史路由日历" aria-expanded={!!month} aria-controls={month ? calendarId : undefined}
            onClick={() => setMonth(month ? '' : selected.day.slice(0, 7))}>
            <CalendarDays size={15} />
            <time dateTime={selected.round.collected_at}>{selected.day.slice(5).replace('-', '/')} {selected.time.slice(0,5)}<span>{selected.time.slice(5)}</span></time>
            <ChevronDown size={12} />
          </button>
        )}
        <button type="button" className="hm-route-action" onClick={() => { setRunError(''); refresh(); }}
          disabled={starting || loading} title="刷新路由" aria-label="刷新路由">
          <RefreshCw size={15} className={busy || loading ? 'motion-safe:animate-spin' : ''} />
        </button>
      </div>
      <div className="hm-route-tools">
        {props.familyPicker && <div className="hm-route-family">{props.familyPicker}</div>}
        {both && compact && (
          <SegmentedControl size="xs" aria-label="路由方向" value={direction} onChange={setDirection}
            options={[{ value: 'forward', label: '去程' }, { value: 'reverse', label: '回程' }]} />
        )}
        <div className="hm-route-commands">
          {!visitor && round && (
            <button className="hm-route-action" type="button" aria-label="复制完整路由" title="复制完整路由"
              onClick={() => copyRoute(round, sourceName, targetName, family)}><Copy size={15} /></button>
          )}
          {global && history?.can_configure && (
            <button type="button" className="hm-route-action" onClick={() => setConfiguring(true)}
              title="配置链路" aria-label="配置链路"><Settings2 size={16} /></button>
          )}
          {!visitor && (history?.can_run || busy) && (
            <GlassButton className="hm-primary ml-1 !px-2.5" material="tinted" size="sm"
              title={'立即追踪 · ' + currentMethod} aria-label={busy ? '采集中' : '立即追踪'}
              icon={global ? <ArrowLeftRight /> : <Route />} iconPosition="start" disabled={!!busy} onClick={run}>
              <span className="@max-[360px]/link:hidden">{busy ? '采集中' : '追踪'}</span>
            </GlassButton>
          )}
        </div>
      </div>
      <section ref={panel} aria-label={global || both ? '双向路由追踪' : '路由追踪'} className="w-full min-w-0 space-y-2.5 text-xs text-[var(--hm-text)]">
        {month && selected && (
          <RouteCalendar id={calendarId} month={month} entries={entries} selected={selected} visitor={visitor}
            loading={paging} more={!!history?.next_cursor} onMonth={setMonth} onClose={closeCalendar} onPick={pick} />
        )}
        {(runError || error) && <p role="alert" className="text-hm-error">{runError || error}</p>}
        {pageError && (
          <p role="alert" className="text-hm-error">更早的历史尚未加载 · {pageError}
            <button type="button" className="hm-pill-btn ml-2 px-3 py-1.5" onClick={retryPage}>重试</button>
          </p>
        )}
        {!history && !error && <p role="status" className="p-6 text-center text-[var(--hm-muted)]">加载中…</p>}
        {history && (
          <>
            {!visitor && history.last_error && <p role="alert" className="text-hm-error">{history.last_error}</p>}
            {busy && !error && <p role="status" className="text-[var(--hm-muted)]">采集中，完成后自动刷新</p>}
            {global && !round && !selection.when && (
              <div className="space-y-1.5 px-1 text-[11px] leading-relaxed empty:hidden [overflow-wrap:anywhere]">
                {history.selected && (
                  <p className="text-[var(--hm-muted)]">
                    {history.scheduled ? '每 ' + history.interval_hours + ' 小时' : '仅手动'} · {currentMethod}
                    {history.protocol !== 'icmp' && (history.source_port || history.target_port) &&
                      ' · ' + (history.source_port ?? '—') + ' ↔ ' + (history.target_port ?? '—')}
                  </p>
                )}
                <EndpointNote node={history.source} family={family} port={history.source_port} protocol={history.protocol} />
                <EndpointNote node={history.target} family={family} port={history.target_port} protocol={history.protocol} />
              </div>
            )}
            {global && history.reason && <p className="px-1 text-[11px] text-[var(--hm-muted)]">{formatFamilyLabel(family)} · {history.reason}</p>}
            {global && history.warning && <p className="px-1 text-[11px] text-hm-warn">{history.warning}</p>}
            {round && selected ? (
              <>
                <div className="hm-trace-selection">
                  <span className="font-mono" title="本轮实际采集协议">{recordedMethod}</span>
                  {selected.changes.length > 0 && <><b>路由变动</b><ChangeSummary entry={selected} /></>}
                  {selection.when && !month && <button type="button" className="hm-cal-link" onClick={() => {
                    setSelection({ key: '', when: '' });
                  }}>回到最新</button>}
                </div>
                {!visitor && round.china && <ChinaRouteNote record={round.china} />}
                <div key={selected.key} className={'grid min-w-0 items-start gap-3 ' + (both && !compact ? 'grid-cols-2' : 'grid-cols-1')}>
                  {(!compact || !both || direction === 'forward') && (
                    <TracePathLane stops={forward} maxRtt={maxRtt} label={both ? '去程' : '路由追踪'}
                      data={round.forward} from={sourceName} to={targetName} visitor={visitor} onOverridesChanged={overridesChanged} />
                  )}
                  {round.reverse && (!compact || direction === 'reverse') && (
                    <TracePathLane stops={reverse} maxRtt={maxRtt} label="回程" data={round.reverse}
                      from={targetName} to={sourceName} visitor={visitor} reverse onOverridesChanged={overridesChanged} />
                  )}
                </div>
              </>
            ) : !busy && (
              <div className="hm-card-subtle space-y-2 px-4 py-8 text-center text-[var(--hm-muted)]">
                <Route className="mx-auto size-6 opacity-60" />
                <p>{!selection.when ? '暂无路由记录' : paging || loading ? '正在定位所选轮次…' : '当前历史中找不到所选轮次'}</p>
                {selection.when && <button type="button" className="hm-pill-btn px-3 py-1.5"
                  onClick={() => { setMonth(''); setSelection({ key: '', when: '' }); }}>回到最新</button>}
              </div>
            )}
          </>
        )}
      </section>
      {configuring && global && history?.can_configure && (
        <Sheet open onClose={() => setConfiguring(false)} variant="full" desktop="dialog" desktopMaxWidth="max-w-7xl"
          title="配置双向路由" subtitle={sourceName + ' ↔ ' + targetName + ' · ' + currentMethod + ' · ' + formatFamilyLabel(family)}>
          <Suspense fallback={<p role="status" className="text-xs text-[var(--hm-muted)]">加载中…</p>}>
            <GlobalTraceSettings initialSourceId={sourceHostId} initialTargetId={targetHostId} initialFamily={family}
              onSaved={() => { setConfiguring(false); refresh(); }} />
          </Suspense>
        </Sheet>
      )}
    </>
  );
}
