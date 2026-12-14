import { memo, type MouseEvent } from 'react';
import { AlertTriangle, ArrowDownLeft, ArrowLeftRight, ArrowUpRight, Check, Clock, Copy, Folder, Terminal } from 'lucide-react';
import { fmtBps, fmtBytes, fmtRelativeTime, fmtUptime, healthColor } from '../../api';
import { DirectSSHButton } from '../DirectSSHButton';
import { UsageBar } from '../ui/UsageBar';
import { StatusPill } from '../ui/GlassSurface';

interface DiskSnapshot {
  partitions?: { mountpoint: string; used_pct?: number; avail_bytes?: number; total_bytes?: number }[];
  disk_used_pct?: number;
  disk_avail_bytes?: number;
}

interface BillingSnapshot {
  billed_bytes: number;
  billed_p95_mbps: number;
  quota_bytes: number;
  quota_used_pct: number;
}

export function resolveHostDiskStats(lat?: DiskSnapshot | null) {
  const parts = lat?.partitions ?? [];
  const root = parts.find(partition => partition.mountpoint === '/') ?? parts[0];
  return {
    usedPct: root?.used_pct ?? lat?.disk_used_pct ?? null,
    availBytes: root?.avail_bytes ?? lat?.disk_avail_bytes ?? null,
    totalBytes: root?.total_bytes ?? null,
  };
}

export function getHostBillingPct(bill?: BillingSnapshot | null): number | null {
  if (!bill || !(bill.quota_bytes > 0)) return null;
  if (Number.isFinite(bill.quota_used_pct) && bill.quota_used_pct > 0) return bill.quota_used_pct;
  return Number.isFinite(bill.billed_bytes) ? (bill.billed_bytes * 100) / bill.quota_bytes : null;
}

export interface AddressProps {
  hostId: string;
  address: {
    family: 'v4' | 'v6';
    ip: string;
    masked: string;
    hasBoth: boolean;
    isPrivateV4: boolean;
  };
  masked: boolean;
  copied: boolean;
  toggle: (e: MouseEvent, hostId: string, family: 'v4' | 'v6', hasBoth: boolean) => void;
  copy: (e: MouseEvent, hostId: string, ip: string) => void;
}

/** 卡片和表格共享 IP 选择与复制区域。脱敏时悬停和读屏文本也不能显示地址。 */
export function HostAddress({ hostId, address, masked, copied, toggle, copy }: AddressProps) {
  const { family, ip, hasBoth } = address;
  const label = family === 'v6' ? 'IPv6' : 'IPv4';
  const hint = hasBoth ? `切换至 ${family === 'v4' ? 'IPv6' : 'IPv4'}，同时切换 SSH 连接协议` : label;
  const text = masked ? address.masked : ip;
  return (
    <div className="hm-host-address" onClick={e => e.stopPropagation()}>
      <button type="button" className="hm-host-family text-left" title={masked ? hint : `${hint} · ${ip}`}
        disabled={!hasBoth} onClick={e => toggle(e, hostId, family, hasBoth)}>
        <span className={family === 'v6' ? 'text-hm-violet' : 'text-hm-accent'}>
          {label}{hasBoth && <ArrowLeftRight className="size-3" />}
        </span>
        <span className="font-mono truncate">{text}</span>
      </button>
      <button type="button" className="hm-host-copy" onClick={e => copy(e, hostId, ip)}
        aria-label={`复制 ${label}`} title={copied ? '已复制到剪贴板' : `复制 ${label}`}>
        {copied ? <Check className="size-4 text-hm-ok" /> : <Copy className="size-3.5" />}
      </button>
    </div>
  );
}

interface ResourceProps {
  label: string;
  value?: number | null;
  warning?: number;
  caption?: string;
  stale: boolean;
  decimals?: number;
  table?: boolean;
}

export function HostResource({ label, value, caption, warning, stale, decimals = 1, table }: ResourceProps) {
  const percent = typeof value === 'number' && Number.isFinite(value) ? value : null;
  const number = percent === null ? '—' : `${percent.toFixed(decimals)}%`;
  const tone = stale ? 'text-[var(--hm-muted)]' : percent === null ? '' :
    percent >= 90 ? 'text-hm-error' : percent >= (warning ?? 80) ? 'text-hm-warn' : '';
  return (
    <div className="hm-resource" title={caption ? `${label} ${number} · ${caption}` : undefined}>
      <div className="hm-resource-line">
        {!table && <span>{label}</span>}
        <b className={tone}>{number}</b>
      </div>
      {percent !== null && <UsageBar percent={percent} warning={warning} stale={stale} />}
      {caption && <div data-no-num-anim="1" className="hm-resource-note">{caption}</div>}
    </div>
  );
}

const statusLabels: Record<string, string> = {
  pending: '待注册', online: '在线', degraded: '心跳延迟',
  offline: '离线', maintenance: '维护中', retired: '已退役',
};

interface HostCardProps {
  item: {
    host: {
      id: string;
      name: string;
      status?: string;
      iata?: string;
      profile?: string;
      capabilities?: { os?: string; arch?: string; cpu_cores?: number };
      billing?: { use_binary_unit?: boolean };
      modules?: { metrics?: boolean };
      last_heartbeat_at?: string;
      inbound_error?: string;
      ssh_error?: string;
    };
    public_ipv4?: string;
    public_ipv6?: string;
    online: boolean;
    latest?: DiskSnapshot & {
      ts_ms?: number;
      cpu_used_pct?: number;
      mem_used_pct?: number;
      mem_total_bytes?: number;
      health_score?: number;
      net_tx_bps?: number;
      net_rx_bps?: number;
      uptime_sec?: number;
    };
    billing?: BillingSnapshot;
  };
  mobile: boolean;
  stale: boolean;
  folderName?: string;
  addressProps: (item: HostCardProps['item']) => AddressProps | null;
  select: (id: string) => void;
  showError: (e: MouseEvent, name: string, title: string, message: string) => void;
}

export const HostCard = memo(function HostCard({ item, mobile, stale, folderName, addressProps, select, showError }: HostCardProps) {
  const ip = addressProps(item);
  const { host, latest, billing, online } = item;
  const lite = host.profile === 'ops-lite' || !host.modules?.metrics;
  const disk = resolveHostDiskStats(latest);
  const quota = getHostBillingPct(billing);
  const score = latest?.health_score;
  const binary = !!host.billing?.use_binary_unit;
  const mode = host.profile === 'ops-lite' ? '轻量运维' : host.profile === 'monitor-only' ? '仅监控' : '标准';
  const awaitingAgent = !online && !latest && host.status === 'pending';
  const flag = !online ? 'offline' : stale ? 'stale' : host.inbound_error || host.ssh_error ? 'error' : undefined;

  return (
    <article className="hm-host hm-card hm-card-interactive hm-cv-card-lg" data-state={flag}
      onClick={event => { if (!(event.target as Element).closest('button')) select(host.id); }}>
      <div className="hm-host-top">
        <div className="flex-1 min-w-0">
          <h3 className="flex min-w-0 items-center gap-2">
            <span className="hm-host-dot" aria-label={awaitingAgent ? '待注册' : !online ? '离线' : stale ? '数据陈旧' : '在线'} />
            <button type="button" onClick={() => select(host.id)} title={host.name}
              className="text-left truncate font-semibold text-[15px] hover:text-hm-accent">{host.name}</button>
          </h3>
          <div className="hm-host-meta">
            {host.iata && <span className="font-mono">{host.iata}</span>}
            {folderName && !mobile && <span title={folderName}><Folder className="size-3" /><span className="truncate">{folderName}</span></span>}
            {(mobile || lite || !host.capabilities?.arch) && <span>{mode}</span>}
            {!mobile && host.capabilities?.arch && <span>{host.capabilities.os}/{host.capabilities.arch}</span>}
          </div>
        </div>
        {(!latest || lite) && host.profile !== 'ops-lite' && host.status ? (
          <StatusPill tone={awaitingAgent ? 'warn' : 'neutral'} title={host.status}>
            {statusLabels[host.status] || host.status}
          </StatusPill>
        ) : !lite && typeof score === 'number' && (
          <span className="hm-host-score" title="健康分" data-num-anim="metric"
            style={{ color: stale ? 'var(--hm-muted)' : healthColor(score) }}>
            {score.toFixed(0)}<small>分</small>
          </span>
        )}
        <DirectSSHButton host={host} online={online} publicIPv4={item.public_ipv4} publicIPv6={item.public_ipv6}
          preferredFamily={ip ? (ip.address.family === 'v6' ? 'ipv6' : 'ipv4') : undefined}
          preferredIP={ip?.address.ip} size={mobile ? 'mobile-icon' : 'sm'} className="hm-host-ssh" />
      </div>

      {(host.inbound_error || host.ssh_error) && (
        <div className="flex flex-wrap gap-2">
          {host.inbound_error && (
            <button type="button" className="hm-pill-btn text-xs min-h-8 px-2.5 !text-hm-error" title={host.inbound_error}
              onClick={e => showError(e, host.name, '入站监听异常', host.inbound_error!)}>
              <AlertTriangle className="size-3.5" />入站异常
            </button>
          )}
          {host.ssh_error && (
            <button type="button" className="hm-pill-btn text-xs min-h-8 px-2.5 !text-hm-error" title={host.ssh_error}
              onClick={e => showError(e, host.name, 'SSH 异常', host.ssh_error!)}>
              <AlertTriangle className="size-3.5" />SSH 异常
            </button>
          )}
        </div>
      )}
      {ip && <HostAddress {...ip} />}
      {awaitingAgent ? (
        <div className="text-xs text-[var(--hm-muted)]">等待 Agent 注册</div>
      ) : stale && (
        <div className="flex items-center gap-2 text-xs text-[var(--hm-muted)]">
          <StatusPill tone={online ? 'warn' : 'neutral'}><Clock className="size-3" />{online ? '数据陈旧' : '节点已离线'}</StatusPill>
          <span>最后上报 {fmtRelativeTime(latest?.ts_ms || host.last_heartbeat_at)}</span>
        </div>
      )}
      {lite ? (
        <div className="hm-host-lite"><Terminal className="size-4" />{host.profile === 'ops-lite' ? '仅运维模式' : '未启用指标采集'}<span className="ml-auto">查看详情 →</span></div>
      ) : (
        <div className="hm-host-data tabular-nums" data-num-anim="metric">
          <div className="hm-resource-grid">
            <HostResource label="CPU" value={latest?.cpu_used_pct} stale={stale} warning={75}
              caption={host.capabilities?.cpu_cores ? `${host.capabilities.cpu_cores} 核` : '—'} />
            <HostResource label="内存" value={latest?.mem_used_pct} stale={stale}
              caption={latest?.mem_total_bytes ? fmtBytes(latest.mem_total_bytes, true) : '—'} />
            <HostResource label="磁盘" value={disk.usedPct} decimals={0} stale={stale}
              caption={disk.availBytes !== null ? `余 ${fmtBytes(disk.availBytes, true)}` : '—'} />
          </div>
          <div className="hm-host-network">
            <span title="出站"><ArrowUpRight />{latest ? fmtBps(latest.net_tx_bps) : '—'}</span>
            <span title="入站"><ArrowDownLeft />{latest ? fmtBps(latest.net_rx_bps) : '—'}</span>
            {mobile && latest && <span className="hm-host-total">合计 {fmtBps((latest.net_tx_bps || 0) + (latest.net_rx_bps || 0))}</span>}
            <span data-no-num-anim="1" title="运行时长"><Clock />{fmtUptime(latest?.uptime_sec)}</span>
          </div>
          {billing && (
            <div className="hm-host-billing">
              <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
                <span>
                  周期流量 <b>{fmtBytes(billing.billed_bytes, binary)}</b>
                  {quota !== null && <>
                    <span data-no-num-anim="1"> / {fmtBytes(billing.quota_bytes, binary)}</span>
                    <span className={quota >= 95 ? 'text-hm-error' : quota >= 80 ? 'text-hm-warn' : 'text-[var(--hm-text-secondary)]'}>
                      {' '}({quota.toFixed(quota >= 100 ? 0 : 1)}%)
                    </span>
                  </>}
                </span>
                {Number.isFinite(billing.billed_p95_mbps) && <span>95th {billing.billed_p95_mbps.toFixed(1)}M</span>}
              </div>
              {quota !== null && <UsageBar percent={quota} critical={95} className="!h-[3px]" />}
            </div>
          )}
        </div>
      )}
    </article>
  );
});
