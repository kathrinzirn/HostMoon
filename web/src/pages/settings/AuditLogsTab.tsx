import React from 'react';
import { RefreshCw, Search } from 'lucide-react';
import { GlassButton, GlassInput } from '@/components/ui/GlassPrimitives';
import { StatusPill } from '../../components/ui/GlassSurface';
import { fmtTime } from '../../api';

export interface AuditLogsTabProps {
  isMobile: boolean;
  audits: any[];
  filteredAudits: any[];
  auditQuery: string;
  setAuditQuery: (value: string) => void;
  auditRefreshing: boolean;
  refreshAudits: () => Promise<void> | void;
}

export const AuditLogsTab: React.FC<AuditLogsTabProps> = ({
  isMobile,
  audits,
  filteredAudits,
  auditQuery,
  setAuditQuery,
  auditRefreshing,
  refreshAudits,
}) => (
  <div className="space-y-3 text-xs">
    <div className="hm-card p-3.5 flex flex-col md:flex-row md:items-center justify-between gap-2.5">
      <GlassInput
        size="sm"
        value={auditQuery}
        onValueChange={setAuditQuery}
        start={<Search className="w-3.5 h-3.5" />}
        clearLabel="清空"
        placeholder="搜索操作者、来源 IP、动作、目标资源或明细..."
        className="w-full md:flex-1 md:max-w-md"
      />
      <div className="flex items-center justify-between md:justify-end gap-2.5 shrink-0">
        <StatusPill tone="neutral" className="font-mono text-[10.5px]">
          显示 {filteredAudits.length} / {audits.length} 条
        </StatusPill>
        <GlassButton
          size="sm"
          material="clear"
          icon={<RefreshCw className={auditRefreshing ? 'animate-spin' : ''} />}
          iconPosition="start"
          onClick={refreshAudits}
          disabled={auditRefreshing}
          className="shrink-0"
        >
          {auditRefreshing ? '刷新中...' : '刷新'}
        </GlassButton>
      </div>
    </div>

    {isMobile ? (
      <div className="space-y-2.5 text-xs tabular-nums">
        {filteredAudits.length === 0 ? (
          <div className="hm-card p-8 text-center text-[var(--hm-muted)]">
            {audits.length === 0 ? '暂无安全审计记录' : '没有匹配的审计记录'}
          </div>
        ) : (
          filteredAudits.map((a) => (
            <div key={a.id} className="hm-card hm-cv-item p-3.5 space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <StatusPill tone="info" className="font-mono text-[10.5px]">
                  {a.action}
                </StatusPill>
                <span className="font-mono text-[11px] text-[var(--hm-muted)]">{fmtTime(a.at)}</span>
              </div>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] font-mono">
                <span className="text-[var(--hm-text)]">操作者：{a.actor}</span>
                <span className="text-[var(--hm-muted)]">IP：{a.source_ip}</span>
              </div>
              {a.resource && (
                <div className="font-mono text-[11px] text-[var(--hm-text)] break-all">
                  目标：{a.resource}
                </div>
              )}
              {a.detail && (
                <div className="text-[11px] text-[var(--hm-muted)] leading-relaxed break-words pt-1.5 border-t border-[var(--hm-border)]">
                  {a.detail}
                </div>
              )}
            </div>
          ))
        )}
      </div>
    ) : (
      <div className="hm-card overflow-x-auto text-xs">
        <table className="hm-table w-full text-left tabular-nums">
          <thead className="border-b border-[var(--hm-border)] text-[var(--hm-muted)]">
            <tr>
              <th className="py-2.5 px-4">时间</th>
              <th className="py-2.5 px-3">操作者</th>
              <th className="py-2.5 px-3">来源 IP</th>
              <th className="py-2.5 px-3">动作</th>
              <th className="py-2.5 px-3">目标资源</th>
              <th className="py-2.5 px-3">明细</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--hm-border)]">
            {filteredAudits.length === 0 ? (
              <tr>
                <td colSpan={6} className="py-10 text-center text-[var(--hm-muted)]">
                  {audits.length === 0 ? '暂无安全审计记录' : '没有匹配的审计记录'}
                </td>
              </tr>
            ) : (
              filteredAudits.map((a) => (
                <tr key={a.id} className="hm-cv-row">
                  <td className="py-2.5 px-4 text-[var(--hm-muted)] whitespace-nowrap">{fmtTime(a.at)}</td>
                  <td className="py-2.5 px-3 font-mono text-hm-accent whitespace-nowrap">{a.actor}</td>
                  <td className="py-2.5 px-3 font-mono text-[var(--hm-muted)] whitespace-nowrap">{a.source_ip}</td>
                  <td className="py-2.5 px-3 whitespace-nowrap">
                    <StatusPill tone="neutral" className="font-mono text-[10.5px] px-2 py-0">
                      {a.action}
                    </StatusPill>
                  </td>
                  <td className="py-2.5 px-3 font-mono text-[var(--hm-text)] max-w-[240px] truncate" title={a.resource || ''}>
                    {a.resource || '—'}
                  </td>
                  <td className="py-2.5 px-3 text-[var(--hm-muted)] max-w-[320px] truncate" title={a.detail || ''}>
                    {a.detail || '—'}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    )}
  </div>
);

export default AuditLogsTab;
