import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Terminal, RefreshCw, Power, AlertTriangle, CheckCircle2, X } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { apiFetch, fmtTime } from '../api';
import { useVisibilityRefresh } from '../hooks/useVisibilityRefresh';
import { ConfirmGlassDialog, SectionHeader, StatusPill, notify } from './ui/GlassSurface';
import type { DirectSSHConnection, DirectSSHRevokeStatus } from '../utils/directSsh';

interface DirectSSHConnectionsPanelProps {
  hostId?: string;
  compact?: boolean;
}

export const DirectSSHConnectionsPanel: React.FC<DirectSSHConnectionsPanelProps> = ({ hostId, compact = false }) => {
  const [conns, setConns] = useState<DirectSSHConnection[]>([]);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState('');
  const [revokingId, setRevokingId] = useState('');
  const [confirmTarget, setConfirmTarget] = useState<DirectSSHConnection | null>(null);
  const [notice, setNotice] = useState('');

  const aliveRef = useRef(true);
  const inFlightRef = useRef(false);

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const load = useCallback(async (silent = false) => {
    if (silent && inFlightRef.current) return;
    inFlightRef.current = true;
    if (!silent) setLoading(true);
    setErr('');
    try {
      const qs = hostId ? `?host_id=${encodeURIComponent(hostId)}` : '';
      const res = await apiFetch<{ connections?: DirectSSHConnection[] }>(`/api/v1/ssh/connections${qs}`);
      if (!aliveRef.current) return;
      setConns(res?.connections || []);
    } catch (ex: any) {
      if (!aliveRef.current) return;
      setErr(ex?.message || '加载活跃 SSH 会话失败');
    } finally {
      inFlightRef.current = false;
      if (aliveRef.current && !silent) setLoading(false);
    }
  }, [hostId]);

  useEffect(() => {
    void load(false);
    const tick = () => {
      if (typeof document !== 'undefined' && document.hidden) return;
      void load(true);
    };
    const poll = window.setInterval(tick, 10_000);
    return () => {
      window.clearInterval(poll);
    };
  }, [load]);

  useVisibilityRefresh(() => {
    void load(true);
  }, 8000);

  const executeRevoke = async (c: DirectSSHConnection) => {
    if (revokingId) return;
    const hostLabel = c.host_name || c.host_id;
    setRevokingId(c.connection_id);
    setErr('');
    setNotice('');
    try {
      const st = await apiFetch<DirectSSHRevokeStatus>(`/api/v1/ssh/connections/${c.connection_id}/revoke`, {
        method: 'POST',
        body: JSON.stringify({ reason: 'admin_revoke' }),
      });
      setConfirmTarget(null);
      const text = st.offline
        ? `SSH 连接已撤销（${hostLabel} 重连后生效）`
        : `SSH 连接已断开（${hostLabel}）`;
      setNotice(text);
      notify.success(text);
      await load(true);
    } catch (ex: any) {
      const msg = ex?.message || '断开连接失败';
      setErr(msg);
      notify.error('断开 SSH 连接失败', msg);
      throw ex;
    } finally {
      setRevokingId('');
    }
  };

  return (
    <div className={compact ? 'space-y-3 text-xs' : 'hm-card p-4 md:p-5 space-y-3.5 text-xs'}>
      <SectionHeader
        icon={compact ? undefined : <Terminal />}
        title={
          <span className="inline-flex items-center gap-2">
            {compact && <Terminal className="w-4 h-4 text-hm-accent shrink-0" />}
            <span>活跃 SSH 会话</span>
            <StatusPill tone={conns.length > 0 ? 'info' : 'neutral'} className="font-mono">
              {conns.length}
            </StatusPill>
          </span>
        }
        actions={
          <GlassButton
            size="sm"
            iconPosition="start"
            icon={<RefreshCw className={loading ? 'animate-spin' : undefined} />}
            disabled={loading}
            onClick={() => load(false)}
          >
            刷新
          </GlassButton>
        }
      />

      {err && (
        <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error flex items-center gap-2">
          <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
          <span>{err}</span>
        </div>
      )}

      {notice && (
        <div className="p-3 rounded-[14px] bg-hm-positive/12 border border-hm-positive/28 text-hm-ok flex items-center justify-between gap-2">
          <span className="inline-flex items-center gap-1.5 font-medium">
            <CheckCircle2 className="w-3.5 h-3.5 shrink-0" />
            {notice}
          </span>
          <button
            type="button"
            onClick={() => setNotice('')}
            aria-label="关闭提示"
            className="hm-pill-btn size-7 !p-0 mobile:min-w-[32px] mobile:min-h-[32px]"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}

      {loading && conns.length === 0 ? (
        <div className="py-6 text-center text-[var(--hm-muted)]">正在加载活跃 SSH 会话...</div>
      ) : conns.length === 0 ? (
        <div className="py-6 text-center text-[var(--hm-muted)] hm-card-subtle">当前无活跃 SSH 会话</div>
      ) : (
        <>
          {/* 移动端（<768px）：卡片列表 */}
          <div className="md:hidden space-y-2.5 tabular-nums">
            {conns.map((c) => {
              const busy = revokingId === c.connection_id;
              return (
                <div
                  key={c.connection_id}
                  className="hm-card-subtle p-3.5 space-y-2.5"
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 space-y-1">
                      {!hostId && (
                        <div className="font-semibold text-sm text-[var(--hm-text)] truncate">
                          {c.host_name || c.host_id}
                        </div>
                      )}
                      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                        <StatusPill tone="info" className="font-mono">
                          {c.target_user}
                        </StatusPill>
                        <span className="font-mono text-[var(--hm-text)] break-all">
                          {c.remote_ip || '—'}
                        </span>
                      </div>
                    </div>
                  </div>
                  <div className="grid grid-cols-2 gap-2 text-[11px] text-[var(--hm-muted)]">
                    <div>
                      <div>建连时间</div>
                      <div className="font-mono text-[var(--hm-text)] mt-0.5">{fmtTime(c.started_at)}</div>
                    </div>
                    <div>
                      <div>会话到期</div>
                      <div className="font-mono text-[var(--hm-text)] mt-0.5">{fmtTime(c.session_expires_at)}</div>
                    </div>
                  </div>
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => setConfirmTarget(c)}
                    className="hm-pill-btn w-full min-h-[42px] px-3 !border-hm-negative/32 !bg-hm-negative/12 !text-hm-error text-xs font-semibold"
                  >
                    <Power className="w-3.5 h-3.5 shrink-0" />
                    <span>{busy ? '断开中...' : '断开连接'}</span>
                  </button>
                </div>
              );
            })}
          </div>

          {/* 桌面端（≥768px）：统一 .hm-table 分组表格 */}
          <div className="hidden md:block overflow-x-auto rounded-[14px] border border-[var(--hm-border)]">
            <table className="hm-table w-full text-left tabular-nums border-collapse">
              <thead className="border-b border-[var(--hm-border)]">
                <tr>
                  {!hostId && <th className="py-2.5 px-3">节点</th>}
                  <th className="py-2.5 px-3">账户</th>
                  <th className="py-2.5 px-3">来源 IP</th>
                  <th className="py-2.5 px-3">建连时间</th>
                  <th className="py-2.5 px-3">会话到期</th>
                  <th className="py-2.5 px-3 text-right">操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--hm-border)]">
                {conns.map((c) => {
                  const busy = revokingId === c.connection_id;
                  return (
                    <tr key={c.connection_id}>
                      {!hostId && (
                        <td className="py-2.5 px-3 font-medium text-[var(--hm-text)] whitespace-nowrap">
                          {c.host_name || c.host_id}
                        </td>
                      )}
                      <td className="py-2.5 px-3 whitespace-nowrap">
                        <StatusPill tone="info" className="font-mono">
                          {c.target_user}
                        </StatusPill>
                      </td>
                      <td className="py-2.5 px-3 font-mono text-[var(--hm-text-secondary)] whitespace-nowrap">
                        {c.remote_ip || '—'}
                      </td>
                      <td className="py-2.5 px-3 font-mono text-[var(--hm-muted)] whitespace-nowrap">
                        {fmtTime(c.started_at)}
                      </td>
                      <td className="py-2.5 px-3 font-mono text-[var(--hm-muted)] whitespace-nowrap">
                        {fmtTime(c.session_expires_at)}
                      </td>
                      <td className="py-2.5 px-3 text-right whitespace-nowrap">
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => setConfirmTarget(c)}
                          className="hm-pill-btn h-7 px-3 text-[11px] !border-hm-negative/32 !bg-hm-negative/12 !text-hm-error hover:!bg-hm-negative/20"
                        >
                          <Power className="w-3 h-3 shrink-0" />
                          <span>{busy ? '断开中...' : '断开连接'}</span>
                        </button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </>
      )}

      {/* 断开 SSH 会话 Liquid Glass 二次确认弹窗 */}
      <ConfirmGlassDialog
        open={Boolean(confirmTarget)}
        onOpenChange={(open) => {
          if (!open && !revokingId) setConfirmTarget(null);
        }}
        icon={<Power className="text-hm-error" />}
        title="确认断开 SSH 会话"
        description={
          confirmTarget
            ? `确定立即断开节点「${confirmTarget.host_name || confirmTarget.host_id}」的活跃 SSH 会话？`
            : undefined
        }
        extraContent={
          confirmTarget ? (
            <div className="hm-card-subtle p-3 font-mono text-[11px] space-y-1 text-[var(--hm-text)] text-left">
              <div>账户：{confirmTarget.target_user}</div>
              <div>来源 IP：{confirmTarget.remote_ip || '未知'}</div>
            </div>
          ) : undefined
        }
        confirmVariant="solid"
        confirmLabel={revokingId ? '断开中...' : '断开会话'}
        cancelLabel="取消"
        onConfirm={() => {
          if (confirmTarget) return executeRevoke(confirmTarget);
          return undefined;
        }}
      />
    </div>
  );
};
