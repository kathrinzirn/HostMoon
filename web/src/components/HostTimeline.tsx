import { useEffect, useState } from 'react';
import { ChevronDown, ChevronRight, History, RefreshCw } from 'lucide-react';
import { apiFetch, fmtTime, REVALIDATE } from '../api';

const labels = {
  metric_peak: '指标', run_start: '开始执行', run_end: '执行结束',
  alert_firing: '告警触发', alert_resolved: '告警恢复',
  // hm:if network
  route_change: '线路变更',
  // hm:end
};
const runStates: Record<string, string> = {
  queued: '排队中', running: '运行中', success: '成功', failed: '失败', cancelled: '已取消',
  interrupted: '已中断', link_lost: '连接丢失', outcome_unknown: '结果待确认',
};
type TimelineEvent = {
  ts_ms: number; kind: keyof typeof labels; ref: string; title: string;
  detail?: string; status: string; peaks?: Record<string, number>;
};
type TimelinePage = { events: TimelineEvent[]; has_more: boolean; next_cursor?: string };
type RunDetail = {
  status: string; actor: string; started_at?: string; ended_at?: string; error?: string;
  attempts?: { id: number; step_name: string; host_name: string; status: string; exit_code?: number;
    stdout: string; stderr: string; truncated: boolean }[];
};

const metricUnits: Record<string, [string, number, string]> = {
  cpu_used_pct: ['CPU', 1, '%'], mem_used_pct: ['内存', 1, '%'], disk_io_util_pct: ['磁盘忙时', 1, '%'],
  net_rx_bps: ['接收', 1e6, ' Mbps'], net_tx_bps: ['发送', 1e6, ' Mbps'], tcp_estab: ['TCP 连接', 1, ''],
  disk_read_bps: ['读', 1048576, ' MB/s'], disk_write_bps: ['写', 1048576, ' MB/s'],
  disk_total_bps: ['读写合计', 1048576, ' MB/s'], load1: ['Load 1m', 1, ''], load5: ['Load 5m', 1, ''],
};
function eventInfo(e: TimelineEvent) {
  if (e.peaks) {
    const precision = { '1m': '分钟桶', '1h': '小时桶', mixed: '混合粒度' }[e.status];
    return [precision, ...Object.entries(e.peaks).map(([key, v]) => {
      const [name, divisor, unit] = metricUnits[key] ?? [key, 1, ''];
      return `${name} ${Number((v / divisor).toFixed(2))}${unit}`;
    })].filter(Boolean).join(' · ');
  }
  if (e.kind === 'run_end') return runStates[e.status] ?? e.status;
  return e.detail;
}

type DetailLoader = (ref: string, signal: AbortSignal) => Promise<React.ReactNode>;

const loadRun: DetailLoader = async (ref, signal) => {
  const run = await apiFetch<RunDetail>(`/api/v1/runs/${ref}`, { ...REVALIDATE, signal });
  return <>
    <div>{runStates[run.status] ?? run.status} · {run.actor} · {fmtTime(run.started_at)} – {fmtTime(run.ended_at)}</div>
    {run.error && <p className="text-hm-error">{run.error}</p>}
    {run.attempts?.map((a) => (
      <div key={a.id}>
        <div>{a.step_name} · {a.host_name} · {runStates[a.status] ?? a.status}{a.exit_code != null && ` · 退出码 ${a.exit_code}`}</div>
        {(a.stdout || a.stderr) && <details>
          <summary className="cursor-pointer text-hm-accent">查看输出{a.truncated && '（已截断）'}</summary>
          <pre className="mt-1 max-h-56 overflow-auto whitespace-pre-wrap break-all">{[a.stdout, a.stderr].filter(Boolean).join('\n')}</pre>
        </details>}
      </div>
    ))}
  </>;
};

const detailLoaders: Partial<Record<TimelineEvent['kind'], DetailLoader>> = {
  run_start: loadRun,
  run_end: loadRun,
};

function EventDetail({ event }: { event: TimelineEvent }) {
  const [content, setContent] = useState<React.ReactNode>('正在读取详情…');
  useEffect(() => {
    const load = detailLoaders[event.kind];
    if (!load) return;
    const controller = new AbortController();
    const { signal } = controller;
    load(encodeURIComponent(event.ref), signal).then(
      (detail) => { if (!signal.aborted) setContent(detail); },
      (e) => { if (!signal.aborted) setContent(e.message || '详情加载失败'); }
    );
    return () => controller.abort();
  }, [event.kind, event.ref]);

  return (
    <div className="hm-card-subtle mt-2 space-y-2 p-3 text-xs break-words whitespace-pre-wrap">
      <div className="font-mono text-[var(--hm-muted)]">{event.ref}</div>
      {content}
    </div>
  );
}

type Props = { hostId: string; fromMs: number; toMs: number; onZoom: (from: number, to: number) => void };

function TimelineList({ hostId, fromMs, toMs, onZoom }: Props) {
  const [cursors, setCursors] = useState(['']);
  const [page, setPage] = useState<TimelinePage>();
  const [error, setError] = useState('');
  const [expanded, setExpanded] = useState('');
  useEffect(() => {
    const controller = new AbortController();
    setError('');
    setExpanded('');
    setPage(undefined);
    const q = new URLSearchParams({
      from_ms: String(fromMs), to_ms: String(toMs), max_points: '1',
      include_timeline: '1', timeline_limit: '30', timeline_cursor: cursors[cursors.length - 1],
    });
    apiFetch<{ timeline: TimelinePage }>(`/api/v1/hosts/${hostId}/metrics?${q}`, { ...REVALIDATE, signal: controller.signal })
      .then((res) => {
        if (controller.signal.aborted) return;
        if (res.timeline) setPage(res.timeline);
        else setError('当前服务端尚未提供时间线');
      })
      .catch((e) => { if (!controller.signal.aborted) setError(e.message || '加载时间线失败'); });
    return () => controller.abort();
  }, [hostId, fromMs, toMs, cursors]);

  const next = page?.next_cursor;
  const action = 'text-hm-accent disabled:opacity-50';
  return (
    <div className="mt-3 space-y-2 text-xs">
      <div className="flex flex-wrap justify-between gap-2 text-[var(--hm-muted)]">
        <span>{fmtTime(fromMs)} – {fmtTime(toMs)}</span>
        <button type="button" className={action} onClick={() => setCursors([''])}><RefreshCw className="inline size-3" /> 刷新</button>
      </div>
      <ol className="max-h-[min(48dvh,480px)] overflow-auto pr-1" key={cursors.length}>
        {page?.events.map((event) => {
          const id = event.kind + event.ref;
          const canOpen = Boolean(detailLoaders[event.kind]);
          const dot = event.kind === 'alert_firing' || event.status === 'failed' ? 'bg-hm-negative'
            : event.kind === 'alert_resolved' ? 'bg-hm-positive' : event.kind === 'metric_peak' ? 'bg-hm-violet' : 'bg-hm-accent';
          return (
            <li key={id} className="relative ml-1 border-l border-[var(--hm-border)] py-2 pl-3">
              <span className={`absolute top-3 -left-1 size-2 rounded-full ${dot}`} />
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <time className="font-mono text-[11px] text-[var(--hm-muted)]">{fmtTime(event.ts_ms)}</time>
                <b>{labels[event.kind]}</b>
                <span className="min-w-0 break-all">{event.title}</span>
                {canOpen && <button type="button" className={action} aria-expanded={expanded === id}
                  onClick={() => setExpanded(expanded === id ? '' : id)}>{expanded === id ? '收起详情' : '展开详情'}</button>}
                {event.kind === 'metric_peak' && event.status === '1h'
                  ? <button type="button" className={action} onClick={() => onZoom(event.ts_ms, event.ts_ms + 3600000)}>查看该小时</button>
                  : <button type="button" className={action} onClick={() => onZoom(event.ts_ms - 300000, event.ts_ms + 300000)}>查看前后 5 分钟</button>}
              </div>
              <div className="mt-1 break-words text-[var(--hm-muted)]">{eventInfo(event)}</div>
              {expanded === id && <EventDetail event={event} />}
            </li>
          );
        })}
      </ol>
      {error || (!page ? '正在读取时间线…' : page.events.length === 0 && '所选时段内暂无事件')}
      {(cursors.length > 1 || page?.has_more) && (
        <div className="flex flex-wrap items-center justify-end gap-3 border-t border-[var(--hm-border)] pt-2">
          <span>第 {cursors.length} 页{next && ' · 还有更早事件'}</span>
          {cursors.length > 1 && <button className={action} type="button" onClick={() => setCursors(cursors.slice(0,-1))}>较新一页</button>}
          {next && <button className={action} type="button" onClick={() => setCursors([...cursors, next])}>更早一页</button>}
        </div>
      )}
    </div>
  );
}

export function HostTimeline(props: Props) {
  const [open, setOpen] = useState(false);
  const Chevron = open ? ChevronDown : ChevronRight;
  return (
    <section className="hm-card p-3.5 md:p-4">
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}
        className="flex w-full items-center gap-2 text-left text-xs">
        <History className="size-4 text-hm-accent" />
        <span className="font-semibold">故障时间线</span>
        <Chevron className="ml-auto size-4 text-[var(--hm-muted)]" />
      </button>
      {open && <TimelineList key={`${props.hostId}:${props.fromMs}:${props.toMs}`} {...props} />}
    </section>
  );
}
