import { fmtBytes, fmtTime } from '../api';

type HostSnapshot = {
  host?: { billing?: { use_binary_unit?: boolean } };
  latest?: {
    ts_ms?: number;
    nics?: { name: string }[];
    net_counters_partial?: boolean;
  };
  ingest?: {
    metrics?: { last_received_ms?: number; last_commit_ms?: number; pending_rows?: number };
  };
  billing?: {
    effective_coverage_pct?: number;
    incomplete_intervals?: number;
    covered_ms?: number;
    period_start_ms?: number;
    boundary_estimate?: { from_ms: number; to_ms: number; rx_bytes: number; tx_bytes: number };
  };
  checked_at_ms?: number;
  verifiedAt?: number;
};

export function measuredInterfaces(detail: HostSnapshot) {
  return detail.latest?.nics?.map(nic => nic.name).filter(Boolean).sort().join(', ') || '';
}

export function HostFreshness({ detail }: { detail: HostSnapshot }) {
  const ingest = detail.ingest?.metrics;
  const bill = detail.billing;
  const estimate = bill?.boundary_estimate;
  const binaryUnit = !!detail.host?.billing?.use_binary_unit;
  const names = measuredInterfaces(detail);
  const coverage = bill?.effective_coverage_pct;
  const gaps = bill?.incomplete_intervals;
  const stamps = [
    ['最新采样', detail.latest?.ts_ms],
    ['控制面接收', ingest?.last_received_ms],
    ['最近提交', ingest?.last_commit_ms],
    ['页面核验', detail.verifiedAt],
  ] as const;
  return (
    <section className="hm-card px-3.5 py-3 space-y-2.5 text-[11px] tabular-nums" aria-label="主机监控数据时效">
      <dl className="grid grid-cols-2 gap-y-2 gap-x-3 md:grid-cols-4">
        {stamps.map(([label, time]) => (
          <div key={label}>
            <dt className="text-[var(--hm-muted)]">{label}</dt>
            <dd className="mt-0.5 font-medium text-[var(--hm-text)]">{fmtTime(time)}</dd>
          </div>
        ))}
      </dl>
      <div className="flex flex-wrap gap-x-4 gap-y-1 border-t border-[var(--hm-border)] pt-2 text-[var(--hm-muted)]">
        <span className="min-w-0 break-all">最近计费网卡 <b className="text-[var(--hm-text)]">{names || '暂无记录'}</b></span>
        {detail.latest?.net_counters_partial && <span className="text-hm-warn">网卡计数不完整</span>}
        <span title={`账期起点 ${fmtTime(bill?.period_start_ms)}，按可比较的网卡计数器时长计算`}>
          账期有效覆盖 <b className="text-[var(--hm-text)]">{typeof coverage === 'number' ? `${coverage}%` : '—'}</b>
        </span>
        {typeof gaps === 'number' && <span className={gaps ? 'text-hm-warn' : ''}>不完整区间 {gaps} 段</span>}
        {typeof ingest?.pending_rows === 'number' && <span>待写 {ingest.pending_rows} 条</span>}
        {detail.checked_at_ms && <span>控制面核验 {fmtTime(detail.checked_at_ms)}</span>}
      </div>
      {estimate && (
        <p className="text-hm-warn">
          {fmtTime(estimate.from_ms)} 至 {fmtTime(estimate.to_ms)} 的历史流量仅保留整段合计，
          已按时长估算本账期用量。该段入站最多 {fmtBytes(estimate.rx_bytes, binaryUnit)}，
          出站最多 {fmtBytes(estimate.tx_bytes, binaryUnit)}。
        </p>
      )}
    </section>
  );
}
