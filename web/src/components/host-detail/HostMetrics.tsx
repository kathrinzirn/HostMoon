import { UsageBar } from '../ui/UsageBar';
import type { ReactNode } from 'react';
import { fmtBytes } from '../../api';
import { EChart, type EChartProps } from '../EChart';

type SummaryMetricProps = {
  icon: ReactNode;
  label: string;
  value: ReactNode;
  secondary: ReactNode;
  footer: ReactNode;
  indicator?: ReactNode;
};

export function SummaryMetric({ icon, label, value, secondary, footer, indicator }: SummaryMetricProps) {
  return (
    <div className="flex min-w-0 flex-col px-3 py-3 text-xs text-[var(--hm-muted)] [overflow-wrap:anywhere] md:px-5 md:py-4">
      <dt className="flex flex-wrap items-center justify-between gap-1 font-medium text-[var(--hm-text-secondary)]">
        <span className="flex items-center gap-1.5">
          <span aria-hidden="true" className="text-[var(--hm-accent)] [&_svg]:size-4">{icon}</span>
          {label}
        </span>
        {indicator}
      </dt>
      <dd data-num-anim="kpi" className="mt-2 flex flex-1 flex-col">
        <div className="text-xl font-semibold leading-tight tracking-tight text-[var(--hm-text)] md:text-2xl">{value}</div>
        <div className="mt-1 flex-1 leading-5">{secondary}</div>
        <div className="mt-2 border-t border-[var(--hm-border)] pt-2 leading-5 text-[var(--hm-text-secondary)]">{footer}</div>
      </dd>
    </div>
  );
}

type TrendPanelProps = Pick<EChartProps, 'option' | 'height' | 'fullscreenSubtitle' | 'fullscreenTitle' | 'onTimeRangeSelect'> & {
  title: string;
  emptyText?: string;
  children: ReactNode;
};

export function TrendPanel({ title, emptyText, children, ...chart }: TrendPanelProps) {
  return (
    <section className="hm-card min-w-0 p-3.5 md:p-4">
      <div className="mb-2.5 flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
        <h3 className="text-sm font-semibold text-[var(--hm-text)]">{title}</h3>
        <div
          data-num-anim="metric"
          className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs tabular-nums text-[var(--hm-muted)] [overflow-wrap:anywhere] [&_b]:font-semibold [&_b]:text-[var(--hm-text)]"
        >
          {children}
        </div>
      </div>
      {emptyText ? (
        <div style={{ height: chart.height }} className="flex items-center justify-center text-center text-xs text-[var(--hm-muted)]">{emptyText}</div>
      ) : (
        <EChart {...chart} group="host-detail-metrics" allowFullscreen fullscreenButtonClassName="top-0 right-0" />
      )}
    </section>
  );
}

interface Partition {
  mountpoint: string;
  fstype: string;
  total_bytes: number;
  avail_bytes: number;
  used_pct: number;
}

interface HostSnapshot {
  tcp_estab: number;
  tcp_tw: number;
  sockets_used: number;
  udp_inuse: number;
  partitions?: Partition[];
}

export function HostStorageSnapshot({ latest }: { latest?: HostSnapshot }) {
  const partitions = latest?.partitions ?? [];
  const sockets = [
    ['Estab', latest?.tcp_estab, '不可观测'],
    ['TIME_WAIT', latest?.tcp_tw, '—'],
    ['Sockets', latest?.sockets_used, '—'],
    ['UDP', latest?.udp_inuse, '—'],
  ] as const;

  return (
    <section className="hm-card @container/storage min-w-0 p-3.5 md:p-4">
      <h3 className="text-sm font-semibold text-[var(--hm-text)]">分区容量与 Socket 快照</h3>
      <dl data-num-anim="metric" className="my-3 grid grid-cols-2 gap-2.5 text-xs tabular-nums @[360px]/storage:grid-cols-4">
        {sockets.map(([label, count, empty]) => (
          <div key={label} className="min-w-0">
            <dt className="text-[var(--hm-muted)]">{label}</dt>
            <dd className="mt-1 text-base font-semibold text-[var(--hm-text)] [overflow-wrap:anywhere]">
              {count != null && count >= 0 ? count : empty}
            </dd>
          </div>
        ))}
      </dl>
      {partitions.length === 0 ? (
        <div className="hm-card-subtle py-6 text-center text-xs text-[var(--hm-muted)]">暂无分区数据</div>
      ) : (
        <table role="table" aria-label="磁盘分区容量" className="hm-table block w-full table-fixed text-xs tabular-nums @[480px]/storage:table">
          <thead role="rowgroup" className="sr-only @[480px]/storage:not-sr-only">
            <tr role="row" className="border-y border-[var(--hm-border)]">
              <th scope="col" className="w-[26%] px-1 py-2 text-left">挂载点</th>
              <th scope="col" className="w-[14%] px-1 py-2 text-left">类型</th>
              <th scope="col" className="w-[17%] px-1 py-2 text-right">总量</th>
              <th scope="col" className="w-[17%] px-1 py-2 text-right">可用</th>
              <th scope="col" className="px-1 py-2 text-right">使用率</th>
            </tr>
          </thead>
          <tbody role="rowgroup" className="block divide-y divide-[var(--hm-border)] border-t border-[var(--hm-border)] @[480px]/storage:table-row-group">
            {partitions.map((partition, i) => {
              const pct = Number(partition.used_pct || 0);
              const tone = pct >= 90
                ? 'text-hm-error'
                : pct >= 80 ? 'text-[var(--hm-gold-text)]' : 'text-[var(--hm-text)]';
              return (
                <tr
                  role="row"
                  key={partition.mountpoint || `${partition.fstype || 'part'}-${i}`}
                  className="grid grid-cols-2 items-center gap-2 py-3 [overflow-wrap:anywhere] @[480px]/storage:table-row @[480px]/storage:[&_td]:table-cell @[480px]/storage:[&_td]:px-1 @[480px]/storage:[&_td]:py-2.5"
                >
                  <td role="cell" className="block font-mono font-medium text-[var(--hm-text)]">{partition.mountpoint}</td>
                  <td role="cell" className="block text-right font-mono text-[var(--hm-muted)] @[480px]/storage:text-left">{partition.fstype || '—'}</td>
                  <td role="cell" className="block text-[var(--hm-muted)] @[480px]/storage:text-right">
                    <span aria-hidden="true" className="@[480px]/storage:hidden">总量 </span>
                    {fmtBytes(partition.total_bytes, true)}
                  </td>
                  <td role="cell" data-num-anim="metric" className="block text-right text-[var(--hm-text)]">
                    <span aria-hidden="true" className="@[480px]/storage:hidden">可用 </span>
                    {fmtBytes(partition.avail_bytes, true)}
                  </td>
                  <td role="cell" data-num-anim="metric" className="col-span-2 block">
                    <div className="flex items-center gap-2">
                      <UsageBar percent={pct} />
                      <span className={`min-w-11 text-right font-semibold ${tone}`}>
                        <span aria-hidden="true" className="@[480px]/storage:hidden">已用 </span>
                        {pct.toFixed(1)}%
                      </span>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </section>
  );
}
