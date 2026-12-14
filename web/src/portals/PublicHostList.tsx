import React, { useMemo } from 'react';
import { fmtBps, fmtBytes, fmtRelativeTime, fmtUptime, healthColor } from '../api';
import { groupNodesByContinent } from '../utils/continents';
import { StatusPill } from '../components/ui/GlassSurface';

// 游客列表只消费公开投影。扩展列由所属模块提供，节点本身的指标和账单无需地图或探测数据。
interface HostListProps {
  rows: any[];
  metricTitle?: string;
  actionTitle?: string;
  decorate?: (row: any) => {
    active: boolean;
    select?: () => void;
    badges: React.ReactNode;
    metric: React.ReactNode;
    actions: React.ReactNode;
    compactMetric: React.ReactNode;
    compactActions: React.ReactNode;
  };
}

export function publicHostRow(h: any) {
  return {
    public_id: h.public_id,
    alias: h.alias || h.public_id,
    iata: String(h.iata || '').trim().toUpperCase(),
    region: h.region || '',
    country_code: h.country_code || '',
    lat: h.lat,
    lon: h.lon,
    hasHostMetrics: true,
    online: Boolean(h.online),
    stale: Boolean(h.stale),
    last_seen_ms: h.last_seen_ms,
    health_score: h.health_score,
    cpu_pct: h.cpu_pct,
    mem_pct: h.mem_pct,
    rx_bps: h.rx_bps,
    tx_bps: h.tx_bps,
    uptime_sec: h.uptime_sec,
    billing: h.billing || null,
  };
}

export function PublicHostList({ rows, metricTitle, actionTitle, decorate }: HostListProps) {
  const groupedRows = useMemo(
    () =>
      groupNodesByContinent(rows, (r) => ({
        countryCode: r.country_code,
        iata: r.iata,
        region: r.region,
        name: r.alias,
        lat: r.lat,
        lon: r.lon,
        sortLabel: r.alias,
      })),
    [rows]
  );

  const summary = useMemo(() => {
    const withHost = rows.filter((r) => r.hasHostMetrics);
    const onlineLive = withHost.filter((r) => r.online && !r.stale);
    let txSum = 0;
    let rxSum = 0;
    let hasBw = false;
    let cpuSum = 0;
    let cpuCnt = 0;
    let memSum = 0;
    let memCnt = 0;
    for (const r of onlineLive) {
      if (typeof r.tx_bps === 'number' && Number.isFinite(r.tx_bps)) {
        txSum += r.tx_bps;
        hasBw = true;
      }
      if (typeof r.rx_bps === 'number' && Number.isFinite(r.rx_bps)) {
        rxSum += r.rx_bps;
        hasBw = true;
      }
      if (typeof r.cpu_pct === 'number' && Number.isFinite(r.cpu_pct)) {
        cpuSum += r.cpu_pct;
        cpuCnt++;
      }
      if (typeof r.mem_pct === 'number' && Number.isFinite(r.mem_pct)) {
        memSum += r.mem_pct;
        memCnt++;
      }
    }
    const hasAnyHost = withHost.length > 0;
    const hasAnyBilling = withHost.some((r) => Boolean(r.billing));
    return {
      total: rows.length,
      hostTotal: withHost.length,
      onlineCount: onlineLive.length,
      txSum,
      rxSum,
      hasBw,
      avgCpu: cpuCnt > 0 ? cpuSum / cpuCnt : null,
      avgMem: memCnt > 0 ? memSum / memCnt : null,
      hasAnyHost,
      hasAnyBilling,
    };
  }, [rows]);

  const barToneCls = (pct: number, kind: 'cpu' | 'mem') => {
    if (pct >= 90) return 'bg-hm-negative';
    if (pct >= 75) return 'bg-hm-caution';
    return kind === 'cpu'
      ? 'bg-hm-accent'
      : 'bg-hm-violet dark:bg-[#8E8CFF]';
  };

  if (rows.length === 0) {
    return (
      <div className="py-16 text-center text-xs text-[var(--hm-muted)]">
        暂无公开展示的节点数据
      </div>
    );
  }

  return (
    <div className="space-y-4">
      {/* 轻巧聚合指标条 */}
      {summary.hasAnyHost && (
        <div
          data-num-anim="metric"
          className="flex flex-wrap items-center gap-x-5 gap-y-2 px-3.5 py-2.5 rounded-[14px] bg-black/[0.025] dark:bg-white/[0.035] border border-[var(--hm-border)]/75 text-[11.5px] tabular-nums"
        >
          <div className="inline-flex items-center gap-2">
            <span className="size-2 rounded-full bg-hm-positive" />
            <span className="text-[var(--hm-muted)]">在线</span>
            <span className="font-mono font-semibold text-[var(--hm-text)]">
              {summary.onlineCount}/{summary.hostTotal}
            </span>
          </div>
          {summary.avgCpu !== null && (
            <div className="inline-flex items-center gap-1.5">
              <span className="text-[var(--hm-muted)]">均 CPU</span>
              <span className="font-mono font-semibold text-[var(--hm-text)]">{summary.avgCpu.toFixed(1)}%</span>
            </div>
          )}
          {summary.avgMem !== null && (
            <div className="inline-flex items-center gap-1.5">
              <span className="text-[var(--hm-muted)]">均 RAM</span>
              <span className="font-mono font-semibold text-[var(--hm-text)]">{summary.avgMem.toFixed(1)}%</span>
            </div>
          )}
          {summary.hasBw && (
            <div className="inline-flex items-center gap-1.5 font-mono">
              <span className="text-[var(--hm-muted)] font-sans">总吞吐</span>
              <span className="text-[var(--hm-text)] font-medium">
                ↑ {fmtBps(summary.txSum)} · ↓ {fmtBps(summary.rxSum)}
              </span>
            </div>
          )}
        </div>
      )}

      {/* 桌面端精致 Liquid Glass 列表表格 */}
      <div className="hidden md:block overflow-x-auto rounded-[16px] border border-[var(--hm-border)]/80 bg-white/45 dark:bg-white/[0.018]">
        <table className="w-full text-left border-collapse text-xs">
          <thead>
            <tr className="border-b border-[var(--hm-border)]/80 text-[11px] font-medium text-[var(--hm-muted)] bg-black/[0.02] dark:bg-white/[0.025]">
              <th className="py-2.5 pl-4 pr-3 whitespace-nowrap">节点</th>
              <th className="py-2.5 px-3 whitespace-nowrap">状态</th>
              {summary.hasAnyHost && <th className="py-2.5 px-3 whitespace-nowrap w-[124px]">CPU</th>}
              {summary.hasAnyHost && <th className="py-2.5 px-3 whitespace-nowrap w-[124px]">内存</th>}
              {summary.hasAnyHost && <th className="py-2.5 px-3 whitespace-nowrap">实时流量</th>}
              {summary.hasAnyBilling && <th className="py-2.5 px-3 whitespace-nowrap min-w-[155px]">周期流量</th>}
              {metricTitle && <th className="py-2.5 px-3 whitespace-nowrap text-right">{metricTitle}</th>}
              {summary.hasAnyHost && <th className="py-2.5 px-3 whitespace-nowrap text-right">在线时长</th>}
              {actionTitle && <th className="py-2.5 pl-2 pr-4 whitespace-nowrap text-right">{actionTitle}</th>}
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--hm-border)]/55">
            {groupedRows.map((group) => (
              <React.Fragment key={group.key}>
                {groupedRows.length > 1 && (
                  <tr className="bg-black/[0.015] dark:bg-white/[0.02]">
                    <td
                      colSpan={
                        2 + (actionTitle ? 1 : 0) +
                        (summary.hasAnyHost ? 4 : 0) +
                        (summary.hasAnyBilling ? 1 : 0) +
                        (metricTitle ? 1 : 0)
                      }
                      className="py-1.5 px-4 text-[10.5px] font-semibold tracking-wide text-[var(--hm-muted)]"
                    >
                      {group.label}
                      <span className="ml-1.5 font-mono font-normal opacity-65 tabular-nums">
                        {group.items.length}
                      </span>
                    </td>
                  </tr>
                )}
                {group.items.map((r) => {
                  const extra = decorate?.(r);
                  const isStale = r.hasHostMetrics && (!r.online || r.stale);
                  const hasCpu = r.hasHostMetrics && !isStale && typeof r.cpu_pct === 'number' && Number.isFinite(r.cpu_pct);
                  const hasMem = r.hasHostMetrics && !isStale && typeof r.mem_pct === 'number' && Number.isFinite(r.mem_pct);
                  const hasBw =
                    r.hasHostMetrics &&
                    !isStale &&
                    ((typeof r.tx_bps === 'number' && Number.isFinite(r.tx_bps)) ||
                      (typeof r.rx_bps === 'number' && Number.isFinite(r.rx_bps)));
                  const qPct =
                    r.billing && r.billing.quota_bytes > 0
                      ? Number.isFinite(r.billing.quota_used_pct) && r.billing.quota_used_pct > 0
                        ? r.billing.quota_used_pct
                        : (r.billing.billed_bytes * 100) / r.billing.quota_bytes
                      : null;

                  return (
                    <tr
                      key={r.public_id}
                      onClick={extra?.select}
                      className={`transition-colors ${
                        extra?.select ? 'cursor-pointer' : ''
                      } ${
                        extra?.active
                          ? 'bg-hm-accent/[0.065]'
                          : 'hover:bg-black/[0.025] dark:hover:bg-white/[0.03]'
                      } ${isStale ? 'opacity-65' : ''}`}
                    >
                      <td className="py-3 pl-4 pr-3">
                        <div className="flex items-center gap-2.5 min-w-0">
                          <span
                            className={`size-2 rounded-full shrink-0 ${
                              !isStale
                                ? 'bg-hm-positive'
                                : 'bg-[#8E8E93]'
                            }`}
                          />
                          <span className="font-semibold text-[13px] text-[var(--hm-text)] truncate max-w-[230px]">
                            {r.alias}
                          </span>
                          {r.iata && (
                            <span className="px-1.5 py-0.5 rounded-full bg-[var(--hm-surface-2)] border border-[var(--hm-border)] font-mono text-[10px] font-medium text-[var(--hm-muted)] shrink-0">
                              {r.iata}
                            </span>
                          )}
                          {extra?.badges}
                        </div>
                      </td>

                      <td className="py-3 px-3 whitespace-nowrap tabular-nums">
                        {isStale ? (
                          <StatusPill tone={!r.online ? 'neutral' : 'warn'}>
                            {!r.online ? '离线' : '过期'}
                          </StatusPill>
                        ) : r.hasHostMetrics && r.health_score > 0 ? (
                          <span
                            data-num-anim="metric"
                            className="font-mono font-bold text-[13px]"
                            style={{ color: healthColor(r.health_score) }}
                            title="节点健康评分"
                          >
                            {r.health_score.toFixed(0)}
                          </span>
                        ) : (
                          <span className="text-[11px] text-hm-ok font-medium">在线</span>
                        )}
                      </td>

                      {summary.hasAnyHost && (
                        <td className="py-3 px-3 tabular-nums">
                          {hasCpu ? (
                            <div data-num-anim="metric" className="space-y-1 min-w-[92px]">
                              <div className="font-mono text-[11px] text-[var(--hm-text-secondary)]">
                                {r.cpu_pct.toFixed(1)}%
                              </div>
                              <div className="h-1.5 rounded-full bg-black/[0.07] dark:bg-white/[0.09] overflow-hidden">
                                <div
                                  className={`h-full w-full rounded-full origin-left transition-transform duration-500 ease-out ${barToneCls(r.cpu_pct, 'cpu')}`}
                                  style={{ transform: `scaleX(${Math.max(0, Math.min(1, r.cpu_pct / 100))})` }}
                                />
                              </div>
                            </div>
                          ) : (
                            <span className="text-[var(--hm-muted)] font-mono">—</span>
                          )}
                        </td>
                      )}

                      {summary.hasAnyHost && (
                        <td className="py-3 px-3 tabular-nums">
                          {hasMem ? (
                            <div data-num-anim="metric" className="space-y-1 min-w-[92px]">
                              <div className="font-mono text-[11px] text-[var(--hm-text-secondary)]">
                                {r.mem_pct.toFixed(1)}%
                              </div>
                              <div className="h-1.5 rounded-full bg-black/[0.07] dark:bg-white/[0.09] overflow-hidden">
                                <div
                                  className={`h-full w-full rounded-full origin-left transition-transform duration-500 ease-out ${barToneCls(r.mem_pct, 'mem')}`}
                                  style={{ transform: `scaleX(${Math.max(0, Math.min(1, r.mem_pct / 100))})` }}
                                />
                              </div>
                            </div>
                          ) : (
                            <span className="text-[var(--hm-muted)] font-mono">—</span>
                          )}
                        </td>
                      )}

                      {summary.hasAnyHost && (
                        <td className="py-3 px-3 whitespace-nowrap font-mono text-[11px] text-[var(--hm-text-secondary)] tabular-nums">
                          {hasBw ? (
                            <span data-num-anim="metric">
                              ↑ {fmtBps(r.tx_bps)} <span className="opacity-40">·</span> ↓ {fmtBps(r.rx_bps)}
                            </span>
                          ) : isStale && r.last_seen_ms ? (
                            <span className="text-[var(--hm-muted)] font-sans">{fmtRelativeTime(r.last_seen_ms)}</span>
                          ) : (
                            <span className="text-[var(--hm-muted)]">—</span>
                          )}
                        </td>
                      )}

                      {summary.hasAnyBilling && (
                        <td className="py-3 px-3 tabular-nums">
                          {r.billing ? (
                            <div data-num-anim="metric" className="space-y-1 min-w-[138px]">
                              <div className="flex items-center justify-between gap-2 text-[10.5px] font-mono text-[var(--hm-text-secondary)]">
                                <span className="truncate">
                                  {fmtBytes(r.billing.billed_bytes)}
                                  {qPct !== null && (
                                    <span
                                      className={`ml-1 ${
                                        qPct >= 95
                                          ? 'text-hm-error font-semibold'
                                          : qPct >= 80
                                            ? 'text-hm-warn font-medium'
                                            : 'text-hm-accent'
                                      }`}
                                    >
                                      {qPct >= 100 ? `${qPct.toFixed(0)}%` : `${qPct.toFixed(1)}%`}
                                    </span>
                                  )}
                                </span>
                                <span className="text-[10px] text-[var(--hm-muted)] shrink-0">
                                  95th {r.billing.billed_p95_mbps.toFixed(1)}M
                                </span>
                              </div>
                              {qPct !== null && (
                                <div className="h-1.5 rounded-full bg-black/[0.07] dark:bg-white/[0.09] overflow-hidden">
                                  <div
                                    className={`h-full rounded-full transition-[width] duration-500 ease-out ${
                                      qPct >= 95
                                        ? 'bg-hm-negative'
                                        : qPct >= 80
                                          ? 'bg-hm-caution'
                                          : 'bg-hm-positive'
                                    }`}
                                    style={{ width: `${Math.min(100, qPct)}%` }}
                                  />
                                </div>
                              )}
                            </div>
                          ) : (
                            <span className="text-[var(--hm-muted)] font-mono">—</span>
                          )}
                        </td>
                      )}

                      {metricTitle && (
                        <td className="py-3 px-3 whitespace-nowrap text-right font-mono text-[11px] tabular-nums">
                          {extra?.metric}
                        </td>
                      )}

                      {summary.hasAnyHost && (
                        <td className="py-3 px-3 whitespace-nowrap text-right font-mono text-[11px] text-[var(--hm-muted)] tabular-nums">
                          {r.hasHostMetrics && !isStale && r.uptime_sec > 0 ? fmtUptime(r.uptime_sec) : '—'}
                        </td>
                      )}

                      {actionTitle && (
                        <td className="py-3 pl-2 pr-4 whitespace-nowrap text-right" onClick={e => e.stopPropagation()}>
                          {extra?.actions}
                        </td>
                      )}
                    </tr>
                  );
                })}
              </React.Fragment>
            ))}
          </tbody>
        </table>
      </div>

      {/* 移动端紧凑卡片列表 */}
      <div className="md:hidden space-y-2.5">
        {rows.map((r) => {
          const extra = decorate?.(r);
          const isStale = r.hasHostMetrics && (!r.online || r.stale);
          const hasCpu = r.hasHostMetrics && !isStale && typeof r.cpu_pct === 'number' && Number.isFinite(r.cpu_pct);
          const hasMem = r.hasHostMetrics && !isStale && typeof r.mem_pct === 'number' && Number.isFinite(r.mem_pct);
          return (
            <div
              key={r.public_id}
              onClick={extra?.select}
              className={`p-3.5 rounded-[16px] border space-y-2.5 transition ${
                extra?.active
                  ? 'border-hm-accent/45 bg-hm-accent/[0.06]'
                  : 'border-[var(--hm-border)]/80 bg-white/55 dark:bg-white/[0.025]'
              } ${isStale ? 'opacity-65' : ''}`}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2 min-w-0">
                  <span
                    className={`size-2 rounded-full shrink-0 ${
                      !isStale ? 'bg-hm-positive' : 'bg-[#8E8E93]'
                    }`}
                  />
                  <span className="font-semibold text-[13.5px] truncate text-[var(--hm-text)]">{r.alias}</span>
                  {r.iata && (
                    <span className="px-1.5 py-0.5 rounded-full bg-[var(--hm-surface-2)] border border-[var(--hm-border)] font-mono text-[10px] text-[var(--hm-muted)] shrink-0">
                      {r.iata}
                    </span>
                  )}
                </div>
                <div className="flex items-center gap-1.5 shrink-0">
                  {extra?.compactMetric}
                  {isStale ? (
                    <StatusPill tone={!r.online ? 'neutral' : 'warn'}>{!r.online ? '离线' : '过期'}</StatusPill>
                  ) : r.hasHostMetrics && r.health_score > 0 ? (
                    <span className="font-mono font-bold text-sm tabular-nums" style={{ color: healthColor(r.health_score) }}>
                      {r.health_score.toFixed(0)}
                    </span>
                  ) : null}
                </div>
              </div>
              {(hasCpu || hasMem) && (
                <div data-num-anim="metric" className="grid grid-cols-2 gap-3 text-[11px] tabular-nums">
                  <div>
                    <div className="flex justify-between text-[var(--hm-muted)] mb-1">
                      <span>CPU</span>
                      <span className="font-mono text-[var(--hm-text-secondary)]">{hasCpu ? `${r.cpu_pct.toFixed(1)}%` : '—'}</span>
                    </div>
                    <div className="h-1.5 rounded-full bg-black/[0.07] dark:bg-white/[0.09] overflow-hidden">
                      <div
                        className={`h-full w-full rounded-full origin-left ${barToneCls(hasCpu ? r.cpu_pct : 0, 'cpu')}`}
                        style={{ transform: `scaleX(${hasCpu ? Math.max(0, Math.min(1, r.cpu_pct / 100)) : 0})` }}
                      />
                    </div>
                  </div>
                  <div>
                    <div className="flex justify-between text-[var(--hm-muted)] mb-1">
                      <span>RAM</span>
                      <span className="font-mono text-[var(--hm-text-secondary)]">{hasMem ? `${r.mem_pct.toFixed(1)}%` : '—'}</span>
                    </div>
                    <div className="h-1.5 rounded-full bg-black/[0.07] dark:bg-white/[0.09] overflow-hidden">
                      <div
                        className={`h-full w-full rounded-full origin-left ${barToneCls(hasMem ? r.mem_pct : 0, 'mem')}`}
                        style={{ transform: `scaleX(${hasMem ? Math.max(0, Math.min(1, r.mem_pct / 100)) : 0})` }}
                      />
                    </div>
                  </div>
                </div>
              )}
              {r.hasHostMetrics && !isStale && (
                <div className="flex items-center justify-between gap-2 text-[10.5px] font-mono text-[var(--hm-muted)] pt-2 border-t border-[var(--hm-border)]/60 tabular-nums">
                  <span className="truncate">↑ {fmtBps(r.tx_bps)} · ↓ {fmtBps(r.rx_bps)}</span>
                  <div className="flex items-center gap-2 shrink-0" onClick={(e) => e.stopPropagation()}>
                    {r.uptime_sec > 0 && <span>Up {fmtUptime(r.uptime_sec)}</span>}
                    {extra?.compactActions}
                  </div>
                </div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
