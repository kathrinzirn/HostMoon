import React from 'react';
import { Download, RefreshCw, Trash2 } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { fmtBytes } from '../../api';
import { retentionFields, retentionDraft, resetRetention, type RetentionDraft } from '../../utils/retention';

export interface StorageRetentionTabProps {
  isMobile: boolean;
  storageUsage: any;
  storageRefreshing: boolean;
  retEnforcing: boolean;
  retSaving: boolean;
  retMetricsDays: string;
  setRetMetricsDays: (value: string) => void;
  retNetworkDays: string;
  setRetNetworkDays: (value: string) => void;
  hostRetDraft: Record<string, RetentionDraft>;
  setHostRetDraft: React.Dispatch<React.SetStateAction<Record<string, RetentionDraft>>>;
  hostRetBusy: Record<string, boolean>;
  enforceRetentionNow: () => void;
  recalculateUsage: () => Promise<void>;
  saveGlobalRetention: (e: React.FormEvent) => Promise<void> | void;
  saveHostRetention: (hostId: string, metricsRaw: string, networkRaw: string) => Promise<void> | void;
  purgeHostMetrics: (hostId: string, days: number, hostName?: string) => void;
}

type IngestLane = {
  received_rows: number; committed_rows: number; pending_rows: number; flush_failures: number;
  dropped_rows: number; last_received_ms?: number; last_commit_ms?: number; oldest_pending_sample_ms?: number;
};
type SendLane = {produced_rows: number; acked_rows: number; failed_batches: number; unconfirmed_rows: number};
type Ingest = {metrics: IngestLane; network: IngestLane; agent?: {metrics: SendLane; network: SendLane}};
function IngestDetails({stats}: {stats?: Ingest}) {
  if (!stats) return null;
  return <details className="mt-1 text-xs text-[var(--hm-muted)]">
    <summary className="cursor-pointer">采集与落盘</summary>
    {retentionFields.map(({ key, label }) => {
      const lane = stats[key], agent = stats.agent?.[key];
      return <div key={key} className="mt-2 space-y-1">
        <strong>{label}</strong>
        <div>{agent ? `Agent 产出 ${agent.produced_rows}，确认 ${agent.acked_rows}，未确认 ${agent.unconfirmed_rows}，失败 ${agent.failed_batches} 批` : '暂无 Agent 上报计数'}</div>
        <div>接收 {lane.received_rows}，提交 {lane.committed_rows}，待写 {lane.pending_rows}，刷盘失败 {lane.flush_failures} 次，丢弃 {lane.dropped_rows} 行</div>
        {lane.last_received_ms && <div>最近接收 {new Date(lane.last_received_ms).toLocaleString()}</div>}
        {lane.oldest_pending_sample_ms && <div>最早待写样本 {new Date(lane.oldest_pending_sample_ms).toLocaleString()}</div>}
        {lane.last_commit_ms && <div>最近成功提交 {new Date(lane.last_commit_ms).toLocaleString()}</div>}
      </div>;
    })}
    <div className="mt-1">计数自各进程启动起累计</div>
  </details>;
}

export const StorageRetentionTab: React.FC<StorageRetentionTabProps> = ({
  isMobile,
  storageUsage,
  storageRefreshing,
  retEnforcing,
  retSaving,
  retMetricsDays,
  setRetMetricsDays,
  retNetworkDays,
  setRetNetworkDays,
  hostRetDraft,
  setHostRetDraft,
  hostRetBusy,
  enforceRetentionNow,
  recalculateUsage,
  saveGlobalRetention,
  saveHostRetention,
  purgeHostMetrics,
}) => {
  const hostItems: any[] = storageUsage?.hosts || [];
  const defaults = {
    metrics: storageUsage?.retention?.default_metrics_keep_days || 180,
    network: storageUsage?.retention?.default_network_keep_days || 365,
  };
  const globalDays = { metrics: retMetricsDays, network: retNetworkDays };
  const updateDays = { metrics: setRetMetricsDays, network: setRetNetworkDays };

  function hostEditor(item: any) {
    const saved = retentionDraft(item);
    const draft = hostRetDraft[item.host_id] ?? saved;
    const dirty = retentionFields.some(({ key }) => draft[key].trim() !== saved[key]);
    const hasCustom = retentionFields.some(({ key }) => saved[key] !== '');
    const busy = !!hostRetBusy[item.host_id];
    const reset = () => {
      const next = resetRetention(saved);
      void saveHostRetention(item.host_id, next.metrics, next.network);
    };
    const field = (key: keyof RetentionDraft, label: string) => (
      <input
        type="number" inputMode="numeric" min={1} max={3650}
        aria-label={`${label}保留天数`}
        disabled={busy}
        value={draft[key]}
        placeholder={`默认 ${defaults[key]}天`}
        onChange={e => {
          const value = e.target.value;
          setHostRetDraft(prev => ({
            ...prev,
            [item.host_id]: { ...(prev[item.host_id] ?? saved), [key]: value },
          }));
        }}
        className={`hm-input w-full md:w-24 h-10 md:h-7 px-2.5 font-mono text-xs md:text-[11px] ${
          draft[key].trim() ? '!border-hm-accent/55 !text-hm-accent' : ''
        }`}
      />
    );
    return { draft, dirty, hasCustom, busy, field, reset };
  }

  return (
    <div className="space-y-4 text-xs">
      <div className="hm-card p-4 flex flex-wrap md:flex-nowrap items-center justify-between gap-3">
        <div className="flex-1 min-w-0">
          <div className="text-sm font-semibold text-[var(--hm-text)]">数据保留与存储治理</div>
          <div className="text-[var(--hm-muted)] mt-0.5 tabular-nums flex flex-wrap items-center gap-x-4 gap-y-1">
            <span>时序总占用：<b className="text-hm-accent">{storageUsage ? fmtBytes(storageUsage.total_bytes) : '—'}</b></span>
            <span>节点监控：<b className="text-[var(--hm-text)]">{storageUsage ? fmtBytes(storageUsage.host_metrics_bytes) : '—'}</b></span>
            {storageUsage?.shard_cache && <span>分片句柄 {storageUsage.shard_cache.active}/{storageUsage.shard_cache.limit} · 累计打开 {storageUsage.shard_cache.opens} · 淘汰 {storageUsage.shard_cache.evictions} · 等待 {storageUsage.shard_cache.drain_waits}</span>}
            <span>网络数据：<b className="text-[var(--hm-text)]">{storageUsage ? fmtBytes(storageUsage.net_metrics_bytes) : '—'}</b></span>
          </div>
          {storageUsage?.scanned_at_ms && (
            <p className="mt-1 text-[11px] text-[var(--hm-muted)]">
              磁盘快照 {new Date(storageUsage.scanned_at_ms).toLocaleString()} · 每分钟更新，仅统计已落盘文件
            </p>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2 shrink-0 mobile:w-full">
          <GlassButton
            size="sm"
            material="clear"
            tone="warn"
            disabled={retEnforcing}
            onClick={enforceRetentionNow}
            className="mobile:flex-1"
          >
            {retEnforcing ? '回收中...' : '立即执行超期回收'}
          </GlassButton>
          <GlassButton
            size="sm"
            material="clear"
            icon={<RefreshCw className={storageRefreshing ? 'animate-spin' : ''} />}
            iconPosition="start"
            disabled={storageRefreshing}
            onClick={() => void recalculateUsage()}
          >
            {storageRefreshing ? '读取中…' : '重新核算'}
          </GlassButton>
          <GlassButton
            asChild
            size="sm"
            material="clear"
            tone="ok"
            icon={<Download />}
            iconPosition="start"
            className="mobile:w-full"
          >
            <a href="/api/v1/backup/meta">下载元库热备份</a>
          </GlassButton>
        </div>
      </div>

      {/* 全局默认数据保留策略 */}
      <form onSubmit={saveGlobalRetention} className="hm-card p-4 space-y-3">
        <div className="flex flex-wrap sm:flex-nowrap items-start sm:items-center justify-between gap-3">
          <div className="flex-1 min-w-0">
            <div className="text-sm font-semibold text-[var(--hm-text)]">全局默认数据保留周期</div>
            <div className="text-[11px] text-[var(--hm-muted)] mt-0.5 leading-relaxed">
              高频原始明细自动留存 14 天，超期后保留聚合趋势。后台每 6 小时自动清理超期分片。
            </div>
          </div>
          <GlassButton
            type="submit"
            size="sm"
            material="tinted"
            disabled={retSaving}
            className="shrink-0 mobile:w-full sm:w-auto hm-primary"
          >
            {retSaving ? '保存中...' : '保存全局策略'}
          </GlassButton>
        </div>
        <div className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-1">
          {retentionFields.map(({ key, label, detail, presets }) => (
            <div key={key} className="hm-card-subtle p-3 rounded-xl flex flex-wrap items-center justify-between gap-2.5">
              <div className="min-w-0">
                <div className="font-medium text-[var(--hm-text)]">{label}数据</div>
                <div className="text-[11px] text-[var(--hm-muted)]">{detail}</div>
              </div>
              <div className="flex flex-wrap sm:flex-nowrap items-center gap-2 mobile:w-full sm:w-auto">
                <div className="flex items-center gap-1.5 shrink-0">
                  <input
                    type="number"
                    inputMode="numeric"
                    min={1}
                    max={3650}
                    value={globalDays[key]}
                    onChange={(e) => updateDays[key](e.target.value)}
                    className="hm-input w-20 h-8 mobile:h-10 px-2.5 font-mono tabular-nums text-right"
                  />
                  <span className="text-[var(--hm-muted)]">天</span>
                </div>
                <div className="flex items-center gap-1.5 hm-scroll-x sm:ml-1 flex-1 sm:flex-initial">
                  {presets.map((d) => (
                    <button
                      key={d}
                      type="button"
                      onClick={() => updateDays[key](String(d))}
                      className={`hm-pill-btn h-7 !px-2.5 mobile:min-h-9 text-[10.5px] mobile:text-xs font-mono tabular-nums shrink-0 snap-start ${
                        Number(globalDays[key]) === d ? 'hm-pill-btn-active font-semibold' : ''
                      }`}
                    >
                      {d}天
                    </button>
                  ))}
                </div>
              </div>
            </div>
          ))}
        </div>
      </form>

      {/* 按节点独立保留配置与历史数据清理：按断点条件单份挂载 */}
      {isMobile ? (
        <div className="space-y-2.5 tabular-nums">
          {hostItems.map((item: any) => {
            const { draft, dirty, hasCustom, busy, field, reset } = hostEditor(item);
            return (
              <div key={item.host_id} className={`hm-card hm-cv-item p-3.5 space-y-3 ${busy ? 'opacity-60' : ''}`}>
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0">
                    <div className="font-semibold text-sm text-[var(--hm-text)] truncate">{item.host_name || item.host_id}</div>
                    <div className="text-[11px] font-mono text-[var(--hm-muted)]">
                      {item.shard_count ?? 0} 分片 · 监控 {fmtBytes(item.host_metrics_bytes)} · 网络 {fmtBytes(item.net_metrics_bytes)}
                    </div>
                  </div>
                  <span className="text-hm-accent font-mono font-bold text-sm shrink-0">{fmtBytes(item.total_bytes)}</span>
                </div>

                <IngestDetails stats={item.ingest} />
                <div className="grid grid-cols-2 gap-2">
                  {retentionFields.map(({ key, short }) => (
                    <label key={key}>
                      <span className="block text-[11px] text-[var(--hm-muted)] mb-1">{short}保留 (天)</span>
                      {field(key, short)}
                    </label>
                  ))}
                </div>

                {(dirty || hasCustom) && (
                  <div className="flex items-center gap-2">
                    {dirty && (
                      <button
                        type="button"
                        disabled={busy}
                        onClick={() => void saveHostRetention(item.host_id, draft.metrics, draft.network)}
                        className="hm-pill-btn hm-pill-btn-active flex-1 min-h-10 px-3.5 py-2 justify-center font-semibold text-xs"
                      >
                        保存该节点保留天数
                      </button>
                    )}
                    {!dirty && hasCustom && (
                      <button
                        type="button"
                        disabled={busy}
                        onClick={reset}
                        className="hm-pill-btn flex-1 min-h-10 px-3.5 py-2 justify-center text-xs"
                      >
                        恢复继承全局默认
                      </button>
                    )}
                  </div>
                )}

                <div className="pt-2 border-t border-[var(--hm-border)] flex items-center gap-2">
                  <button
                    type="button"
                    onClick={() => purgeHostMetrics(item.host_id, 7, item.host_name)}
                    className="hm-pill-btn flex-1 min-h-10 px-3 py-2 justify-center text-xs"
                  >
                    清理 7 天前
                  </button>
                  <button
                    type="button"
                    onClick={() => purgeHostMetrics(item.host_id, 0, item.host_name)}
                    className="hm-pill-btn flex-1 min-h-10 px-3 py-2 justify-center text-xs !text-hm-error !border-hm-negative/24 !bg-hm-negative/[0.05] hover:!border-hm-negative/42 hover:!bg-hm-negative/[0.12]"
                  >
                    <Trash2 className="w-3.5 h-3.5" /> 清空历史数据
                  </button>
                </div>
              </div>
            );
          })}
        </div>
      ) : (
        <div className="hm-card overflow-x-auto">
          <table className="hm-table w-full text-left tabular-nums">
            <thead className="border-b border-[var(--hm-border)] text-[var(--hm-muted)]">
              <tr>
                <th className="py-2.5 px-3">节点</th>
                <th className="py-2.5 px-2.5">存储占用（监控 / 网络）</th>
                {retentionFields.map(({ key, short }) => (
                  <th key={key} className="py-2.5 px-2">{short}保留</th>
                ))}
                <th className="py-2.5 px-2">保留策略</th>
                <th className="py-2.5 px-3 text-right">历史清理</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--hm-border)]">
              {hostItems.map((item: any) => {
                const { draft, dirty, hasCustom, busy, field, reset } = hostEditor(item);

                return (
                  <tr key={item.host_id} className={`hm-cv-row ${busy ? 'opacity-60' : ''}`}>
                    <td className="py-2.5 px-3 max-w-[200px]">
                      <div className="font-medium text-[var(--hm-text)] truncate" title={item.host_name || item.host_id}>
                        {item.host_name || item.host_id}
                      </div>
                      <div className="text-[10px] text-[var(--hm-muted)] font-mono truncate">
                        {item.shard_count ?? 0} 个分片 · 合计 {fmtBytes(item.total_bytes)}
                      </div>
                      <IngestDetails stats={item.ingest} />
                    </td>
                    <td className="py-2.5 px-2.5 whitespace-nowrap">
                      <div className="text-hm-accent font-semibold">{fmtBytes(item.total_bytes)}</div>
                      <div className="text-[10px] text-[var(--hm-muted)]">
                        监控 {fmtBytes(item.host_metrics_bytes)} · 网络 {fmtBytes(item.net_metrics_bytes)}
                      </div>
                    </td>
                    {retentionFields.map(({ key, short }) => (
                      <td key={key} className="py-2 px-2">{field(key, short)}</td>
                    ))}
                    <td className="py-2 px-2">
                      <div className="flex items-center gap-1.5">
                        {dirty && (
                          <button
                            type="button"
                            disabled={busy}
                            onClick={() => void saveHostRetention(item.host_id, draft.metrics, draft.network)}
                            className="hm-pill-btn hm-pill-btn-active h-7 !px-2.5 font-semibold text-[11px] whitespace-nowrap"
                          >
                            保存
                          </button>
                        )}
                        {!dirty && hasCustom && (
                          <button
                            type="button"
                            disabled={busy}
                            onClick={reset}
                            className="hm-pill-btn h-7 !px-2.5 text-[10.5px] whitespace-nowrap"
                            title="清除该节点自定义设置，恢复继承全局默认"
                          >
                            重置
                          </button>
                        )}
                      </div>
                    </td>
                    <td className="py-2.5 px-3 text-right whitespace-nowrap">
                      <div className="inline-flex items-center justify-end gap-1.5">
                        <button
                          type="button"
                          onClick={() => purgeHostMetrics(item.host_id, 7, item.host_name)}
                          className="hm-pill-btn h-7 !px-2.5 text-[11px]"
                        >
                          清理 7 天前
                        </button>
                        <button
                          type="button"
                          onClick={() => purgeHostMetrics(item.host_id, 0, item.host_name)}
                          className="hm-pill-btn h-7 !px-2.5 text-[11px] !text-hm-error !border-hm-negative/22 !bg-hm-negative/[0.05] hover:!border-hm-negative/42 hover:!bg-hm-negative/[0.12]"
                        >
                          <Trash2 className="w-3 h-3" /> 清空历史
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
};

export default StorageRetentionTab;
