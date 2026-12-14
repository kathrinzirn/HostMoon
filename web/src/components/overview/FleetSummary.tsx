import { Activity, ArrowDownLeft, ArrowRight, ArrowUpRight, Bell, HardDrive, Server, X } from 'lucide-react';
import { fmtBps, fmtBytes } from '../../api';

interface FleetTotals {
  online_hosts: number;
  total_hosts: number;
  monitored_hosts: number;
  ops_lite_hosts: number;
  total_throughput_bps: number;
  total_connections: number;
  total_30d_tx_bytes: number;
  total_30d_rx_bytes: number;
  firing_alerts: number;
}

function ValueWithUnit({ value }: { value: string }) {
  const [amount, unit] = value.split(' ');
  return <strong className="hm-fleet-value">{amount}<small>{unit}</small></strong>;
}

interface FleetSummaryProps {
  fleet: FleetTotals | null;
  abnormal: number;
  onlyAbnormal: boolean;
  toggleFilter: () => void;
  openAlerts?: () => void;
}

/** 直接使用全网聚合值。筛选仅改变下方主机列表，不改变指标的统计口径。 */
export function FleetSummary({ fleet, abnormal, onlyAbnormal, toggleFilter, openAlerts }: FleetSummaryProps) {
  const online = fleet?.online_hosts ?? 0;
  const total = fleet?.total_hosts ?? 0;
  const rate = total > 0 ? Math.min(100, online / total * 100) : 0;
  const alerts = fleet?.firing_alerts ?? 0;
  const upload = fleet?.total_30d_tx_bytes ?? 0;
  const download = fleet?.total_30d_rx_bytes ?? 0;
  let statusLabel = <><Bell />活跃告警</>;
  let statusValue: React.ReactNode = fleet ? alerts : '—';
  let statusNote: React.ReactNode = !fleet ? '—' : alerts > 0 ? '查看告警事件' : '无活跃告警';
  return (
    <section aria-label="全网概况" className="hm-fleet-summary tabular-nums" data-num-anim="kpi">
      <button
        type="button"
        className="hm-fleet-stat hm-fleet-availability text-left"
        onClick={toggleFilter}
        aria-pressed={onlyAbnormal}
        title={onlyAbnormal ? '恢复显示全部节点' : '筛选离线、数据陈旧或连接异常的节点'}
      >
        <span className="hm-fleet-label">
          在线节点
          {onlyAbnormal
            ? <span className="hm-fleet-exception">仅异常 <X className="size-3" /></span>
            : abnormal > 0 && <span className="hm-fleet-exception">{abnormal} 异常</span>}
        </span>
        <strong className="hm-fleet-value">{fleet ? online : '—'}<small>/ {fleet ? total : '—'}</small></strong>
        <span className="hm-fleet-note">
          监控 {fleet?.monitored_hosts ?? '—'} · 轻量运维 {fleet?.ops_lite_hosts ?? '—'}
        </span>
        <span className="hm-fleet-ring" aria-hidden="true">
          <svg viewBox="0 0 64 64" fill="none" strokeWidth="5">
            <circle cx="32" cy="32" r="28" stroke="#ffffff27" />
            <circle cx="32" cy="32" r="28" stroke="var(--hm-gold)" pathLength="100"
              strokeDasharray="100" strokeDashoffset={100 - rate}
              strokeLinecap={rate ? 'round' : 'butt'} transform="rotate(-90 32 32)" />
          </svg>
          <Server className="size-5" strokeWidth={1.7} />
        </span>
      </button>
      <div className="hm-fleet-stat">
        <span className="hm-fleet-label"><Activity />实时吞吐</span>
        <ValueWithUnit value={fleet ? fmtBps(fleet.total_throughput_bps) : '—'} />
        <span className="hm-fleet-note" title="ESTABLISHED">TCP 连接 {fleet?.total_connections?.toLocaleString() ?? '—'}</span>
      </div>
      <div className="hm-fleet-stat">
        <span className="hm-fleet-label" title="按各主机账单周期聚合"><HardDrive />周期流量</span>
        <ValueWithUnit value={fleet ? fmtBytes(upload + download) : '—'} />
        <span className="hm-fleet-note">
          <span title="出站"><ArrowUpRight />{fleet ? fmtBytes(upload) : '—'}</span>
          <span title="入站"><ArrowDownLeft />{fleet ? fmtBytes(download) : '—'}</span>
        </span>
      </div>
      <button type="button" onClick={openAlerts} disabled={!openAlerts} className="hm-fleet-stat hm-fleet-alerts text-left"
        title={openAlerts ? '查看告警事件' : undefined}>
        <span className="hm-fleet-label">{statusLabel}</span>
        <strong className="hm-fleet-value">{statusValue}</strong>
        <span className={`hm-fleet-note ${alerts > 0 ? 'text-hm-error' : ''}`}>
          {statusNote}
          {openAlerts && <ArrowRight className="size-3.5" />}
        </span>
      </button>
    </section>
  );
}
