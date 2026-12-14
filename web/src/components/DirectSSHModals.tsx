import React, { useMemo, useState } from 'react';
import {
  ShieldCheck, AlertTriangle, Terminal, CheckCircle2, ArrowRight,
  Fingerprint, ChevronDown, ChevronUp
} from 'lucide-react';
import {
  GlassButton,
  GlassButtonGroup,
  GlassButtonGroupItem,
  GlassButtonGroupSeparator,
} from '@/components/ui/GlassPrimitives';
import { Checkbox, Switch } from './ui/GlassControls';
import { apiFetch } from '../api';
import { performPasskeyStepUp } from '../webauthn';
import { Sheet } from './ui/Sheet';
import { StatusPill, type StatusTone, notify } from './ui/GlassSurface';
import type {
  DirectSSHBatchEnableResponse,
  DirectSSHMigratePolicyResponse,
} from '../utils/directSsh';

interface MigratePolicyModalProps {
  host: any;
  onClose: () => void;
  onMigrated: () => void;
}

export const DirectSSHMigratePolicyModal: React.FC<MigratePolicyModalProps> = ({
  host,
  onClose,
  onMigrated,
}) => {
  const defaultPort = Number(host?.inbound?.listen_port) > 0 ? Number(host.inbound.listen_port) : 18445;
  const defaultAddr =
    String(host?.inbound?.listen_addr || '').trim() && !String(host.inbound.listen_addr).startsWith(':')
      ? String(host.inbound.listen_addr).trim()
      : `0.0.0.0:${defaultPort}`;

  const [listenAddr, setListenAddr] = useState(defaultAddr);
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [stepUpHint, setStepUpHint] = useState(false);
  const [err, setErr] = useState('');
  const [result, setResult] = useState<DirectSSHMigratePolicyResponse | null>(null);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busy || !confirmed) return;
    const addr = listenAddr.trim();
    if (!addr || !addr.includes(':')) {
      setErr('请输入有效的监听地址与端口，例如 0.0.0.0:18445');
      return;
    }
    setBusy(true);
    setErr('');
    setStepUpHint(false);

    const callApi = (stepupToken?: string) =>
      apiFetch<DirectSSHMigratePolicyResponse>(`/api/v1/hosts/${host.id}/ssh/migrate-policy`, {
        method: 'POST',
        body: JSON.stringify({
          listen_addr: addr,
          confirm: true,
          ...(stepupToken ? { stepup_token: stepupToken } : {}),
        }),
      });

    try {
      let res: DirectSSHMigratePolicyResponse;
      try {
        res = await callApi();
      } catch (ex: any) {
        if (ex?.code === 'ssh_passkey_stepup_required') {
          setStepUpHint(true);
          const su = await performPasskeyStepUp({
            action: 'ssh_migrate_policy',
            host_id: host.id,
          });
          res = await callApi(su.stepup_token);
        } else {
          throw ex;
        }
      }
      if (!res.ok) {
        setErr(res.error || '开启入站监听失败');
      } else {
        setResult(res);
        notify.success(`节点「${host.name}」已开启入站监听`, res.listen_addr);
        onMigrated();
      }
    } catch (ex: any) {
      setErr(ex?.message || '开启入站监听失败');
    } finally {
      setBusy(false);
      setStepUpHint(false);
    }
  };

  const migrateFormId = 'hm-ssh-migrate-policy-form';

  return (
    <Sheet
      open
      onClose={() => !busy && onClose()}
      dismissible={!busy}
      variant="auto"
      desktop="dialog"
      desktopMaxWidth="max-w-md"
      title={
        <span className="inline-flex items-center gap-2">
          <span className="flex size-7 items-center justify-center rounded-[9px] bg-hm-accent/12 text-hm-accent shrink-0">
            <ShieldCheck className="w-4 h-4" />
          </span>
          <span>开启入站监听</span>
        </span>
      }
      footer={
        result ? (
          <div className="flex justify-end">
            <GlassButton
              size="sm"
              material="tinted"
              onClick={onClose}
              className="w-full sm:w-auto hm-primary"
            >
              完成
            </GlassButton>
          </div>
        ) : (
          <div className="flex flex-col-reverse sm:flex-row sm:justify-end gap-2">
            <GlassButton
              size="sm"
              disabled={busy}
              onClick={onClose}
              className="w-full sm:w-auto"
            >
              取消
            </GlassButton>
            <GlassButton
              type="submit"
              form={migrateFormId}
              size="sm"
              material="tinted"
              disabled={busy || !confirmed}
              className="w-full sm:w-auto hm-primary"
            >
              {busy ? '开启中...' : '确认开启'}
            </GlassButton>
          </div>
        )
      }
    >
      <div className="text-xs">
        {result ? (
          <div className="p-3.5 rounded-[14px] bg-hm-positive/12 border border-hm-positive/28 text-hm-ok space-y-1">
            <div className="font-semibold flex items-center gap-1.5">
              <CheckCircle2 className="w-4 h-4 shrink-0" />
              节点「{host.name}」已开启入站监听
            </div>
            <div className="font-mono text-[11px]">监听地址：{result.listen_addr}</div>
          </div>
        ) : (
          <form id={migrateFormId} onSubmit={submit} className="space-y-3.5">
            <div className="p-3.5 hm-card-subtle space-y-1 text-[var(--hm-muted)] leading-relaxed">
              <div>
                目标节点：<b className="text-[var(--hm-text)]">{host.name}</b>
              </div>
              <div className="text-[11px]">
                当前节点尚未开启入站监听。确认后将远程更新该节点的入站配置，节点 ID、证书与历史数据均保持不变。
              </div>
            </div>

            <div>
              <label className="block text-[var(--hm-muted)] mb-1.5">监听地址与端口 *</label>
              <input
                required
                value={listenAddr}
                onChange={(e) => setListenAddr(e.target.value)}
                placeholder="例如 0.0.0.0:18445"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                className="hm-input w-full min-h-[42px] sm:min-h-0 px-3 py-2 font-mono text-xs"
              />
            </div>

            <div className="flex items-start gap-2.5 p-3.5 hm-card-subtle text-[var(--hm-text)] min-h-[44px]">
              <div className="mt-0.5 shrink-0">
                <Checkbox
                  size="sm"
                  label=""
                  aria-label={`确认在节点 ${host.name} 开启入站监听`}
                  checked={confirmed}
                  onChange={setConfirmed}
                />
              </div>
              <span
                onClick={() => setConfirmed((v) => !v)}
                className="leading-relaxed cursor-pointer select-none"
              >
                确认在节点 <b>{host.name}</b> 的{' '}
                <code className="font-mono break-all text-hm-accent">
                  {listenAddr.trim() || '指定地址'}
                </code>{' '}
                开启入站监听
              </span>
            </div>

            {stepUpHint && (
              <div className="p-3 rounded-[14px] bg-hm-accent/12 border border-hm-accent/28 text-hm-accent flex items-center gap-2">
                <Fingerprint className="w-4 h-4 shrink-0" />
                <span>请在浏览器中完成 Passkey 验证...</span>
              </div>
            )}

            {err && (
              <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error flex items-start gap-2">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                <span>{err}</span>
              </div>
            )}
          </form>
        )}
      </div>
    </Sheet>
  );
};

interface BatchEnableModalProps {
  fleetHosts: any[];
  onClose: () => void;
  onCompleted: () => void;
  onSelectHost?: (hostId: string) => void;
}

export const DirectSSHBatchEnableModal: React.FC<BatchEnableModalProps> = ({
  fleetHosts,
  onClose,
  onCompleted,
  onSelectHost,
}) => {
  const classified = useMemo(() => {
    const eligible: any[] = [];
    const alreadyEnabled: any[] = [];
    const needMigrate: any[] = [];
    const forbidden: Array<{ item: any; reason: string }> = [];

    for (const item of fleetHosts || []) {
      const h = item?.host;
      if (!h) continue;
      if (h.kind !== 'agent') {
        forbidden.push({ item, reason: '不支持' });
        continue;
      }
      if (h.profile === 'monitor-only' || !h.modules?.ops || h.policy_allow_ops === false) {
        forbidden.push({ item, reason: '仅监控节点' });
        continue;
      }
      if (h.policy_allow_inbound === false) {
        needMigrate.push(item);
        continue;
      }
      if (h.inbound?.ssh_enabled) {
        alreadyEnabled.push(item);
        continue;
      }
      eligible.push(item);
    }
    return { eligible, alreadyEnabled, needMigrate, forbidden };
  }, [fleetHosts]);

  const [selectedIds, setSelectedIds] = useState<string[]>(() =>
    classified.eligible.filter((x) => x.online).map((x) => x.host.id)
  );
  const [openInboundIfNeeded, setOpenInboundIfNeeded] = useState(true);
  const [defaultPort, setDefaultPort] = useState('18445');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [report, setReport] = useState<DirectSSHBatchEnableResponse | null>(null);
  const [showForbiddenList, setShowForbiddenList] = useState(false);

  const toggleId = (id: string) => {
    setSelectedIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  };

  const handleSubmit = async () => {
    if (busy || selectedIds.length === 0) return;
    const port = Number(defaultPort) || 18445;
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      setErr('默认入站端口必须为 1~65535 之间的整数');
      return;
    }
    setBusy(true);
    setErr('');
    try {
      const res = await apiFetch<DirectSSHBatchEnableResponse>('/api/v1/hosts/ssh/batch-enable', {
        method: 'POST',
        body: JSON.stringify({
          host_ids: selectedIds,
          default_listen_port: port,
          open_inbound_if_needed: openInboundIfNeeded,
        }),
      });
      setReport(res);
      notify.success('批量开启 SSH 已完成', `已开启 ${res.enabled} 台 · 跳过 ${res.skipped} 台 · 失败 ${res.failed} 台`);
      onCompleted();
    } catch (ex: any) {
      setErr(ex?.message || '批量开启 SSH 失败');
    } finally {
      setBusy(false);
    }
  };

  const statusTone = (status: string): StatusTone => {
    switch (status) {
      case 'enabled':
        return 'ok';
      case 'already_enabled':
        return 'info';
      case 'skipped':
        return 'warn';
      default:
        return 'error';
    }
  };

  const statusText = (status: string) => {
    switch (status) {
      case 'enabled':
        return '已开启';
      case 'already_enabled':
        return '已开启';
      case 'skipped':
        return '已跳过';
      default:
        return '失败';
    }
  };

  return (
    <Sheet
      open
      onClose={() => !busy && onClose()}
      dismissible={!busy}
      variant="full"
      desktop="dialog"
      desktopMaxWidth="max-w-2xl"
      closeLabel="取消"
      title={
        <span className="inline-flex items-center gap-2">
          <span className="flex size-7 items-center justify-center rounded-[9px] bg-hm-accent/12 text-hm-accent shrink-0">
            <Terminal className="w-4 h-4" />
          </span>
          <span>批量开启 SSH</span>
        </span>
      }
      footer={
        report ? (
          <div className="flex justify-end">
            <GlassButton
              size="sm"
              material="tinted"
              onClick={onClose}
              className="w-full md:w-auto hm-primary"
            >
              完成
            </GlassButton>
          </div>
        ) : (
          <div className="flex flex-col-reverse md:flex-row md:justify-end gap-2">
            <GlassButton
              size="sm"
              disabled={busy}
              onClick={onClose}
              className="hidden md:inline-flex"
            >
              取消
            </GlassButton>
            <GlassButton
              size="sm"
              material="tinted"
              disabled={busy || selectedIds.length === 0}
              onClick={handleSubmit}
              className="w-full md:w-auto hm-primary"
            >
              {busy ? '开启中...' : `为 ${selectedIds.length} 台开启 SSH`}
            </GlassButton>
          </div>
        )
      }
    >
      <div className="space-y-4 text-xs">
        {err && (
          <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error flex items-start gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
            <span>{err}</span>
          </div>
        )}

        {report ? (
          <div className="space-y-3">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <StatusPill tone="ok" dot>已开启：{report.enabled}</StatusPill>
              {report.skipped > 0 && (
                <StatusPill tone="warn" dot>跳过：{report.skipped}</StatusPill>
              )}
              {report.failed > 0 && (
                <StatusPill tone="error" dot>失败：{report.failed}</StatusPill>
              )}
              <span className="text-[var(--hm-muted)] ml-auto tabular-nums">共 {report.total} 台</span>
            </div>

            {/* 移动端结果卡片列表 */}
            <div className="md:hidden space-y-2 tabular-nums">
              {(report.results || []).map((r) => (
                <div key={r.host_id} className="hm-card-subtle p-3 space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-semibold text-sm text-[var(--hm-text)] truncate">{r.host_name || r.host_id}</span>
                    <StatusPill tone={statusTone(r.status)}>
                      {statusText(r.status)}
                    </StatusPill>
                  </div>
                  <div className="font-mono text-[11px] text-[var(--hm-muted)]">
                    监听端口：<span className="text-[var(--hm-text)]">{r.listen_addr || '—'}</span>
                  </div>
                  <div className="text-[11px] text-[var(--hm-muted)] leading-relaxed">
                    {r.reason || (r.inbound_opened ? '已同步开启入站并启用 SSH' : '复用现有入站端口')}
                  </div>
                </div>
              ))}
            </div>

            {/* 桌面端结果表格 */}
            <div className="hidden md:block overflow-x-auto rounded-[14px] border border-[var(--hm-border)]">
              <table className="hm-table w-full text-left tabular-nums border-collapse">
                <thead className="border-b border-[var(--hm-border)]">
                  <tr>
                    <th className="py-2.5 px-3">节点</th>
                    <th className="py-2.5 px-2">结果</th>
                    <th className="py-2.5 px-2">监听端口</th>
                    <th className="py-2.5 px-3">说明</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--hm-border)]">
                  {(report.results || []).map((r) => (
                    <tr key={r.host_id}>
                      <td className="py-2.5 px-3 font-medium text-[var(--hm-text)] whitespace-nowrap">{r.host_name || r.host_id}</td>
                      <td className="py-2.5 px-2 whitespace-nowrap">
                        <StatusPill tone={statusTone(r.status)}>
                          {statusText(r.status)}
                        </StatusPill>
                      </td>
                      <td className="py-2.5 px-2 font-mono text-[11px] text-[var(--hm-text-secondary)] whitespace-nowrap">
                        {r.listen_addr || '—'}
                      </td>
                      <td className="py-2.5 px-3 text-[var(--hm-muted)]">
                        {r.reason || (r.inbound_opened ? '已同步开启入站并启用 SSH' : '复用现有入站端口')}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        ) : (
          <>
            <div className="hm-card-subtle p-3.5 flex flex-col sm:flex-row sm:items-center justify-between gap-3">
              <div className="flex items-center gap-2.5 text-[var(--hm-text)] min-h-[36px]">
                <Switch
                  size="sm"
                  label=""
                  aria-label="未开启入站监听的节点同步开启入站"
                  checked={openInboundIfNeeded}
                  onChange={setOpenInboundIfNeeded}
                />
                <span
                  onClick={() => setOpenInboundIfNeeded((v) => !v)}
                  className="cursor-pointer select-none font-medium"
                >
                  未开启入站监听的节点同步开启入站
                </span>
              </div>
              <div className="flex items-center justify-between sm:justify-end gap-2 shrink-0">
                <span className="text-[var(--hm-muted)]">默认端口</span>
                <input
                  type="number"
                  inputMode="numeric"
                  min={1}
                  max={65535}
                  value={defaultPort}
                  onChange={(e) => setDefaultPort(e.target.value)}
                  className="hm-input w-24 sm:w-20 h-8 px-2.5 font-mono text-xs"
                />
              </div>
            </div>

            <div className="space-y-2.5">
              <div className="flex items-center justify-between gap-2">
                <span className="font-semibold text-[var(--hm-text)] tabular-nums">
                  可开启节点（{selectedIds.length} / {classified.eligible.length}）
                </span>
                {classified.eligible.length > 0 && (
                  <GlassButtonGroup material="clear" size="sm" aria-label="批量选择操作">
                    <GlassButtonGroupItem onClick={() => setSelectedIds(classified.eligible.map((x) => x.host.id))}>
                      全选
                    </GlassButtonGroupItem>
                    <GlassButtonGroupSeparator />
                    <GlassButtonGroupItem onClick={() => setSelectedIds([])}>
                      清空
                    </GlassButtonGroupItem>
                  </GlassButtonGroup>
                )}
              </div>

              {classified.eligible.length === 0 ? (
                <div className="p-5 hm-card-subtle text-center text-[var(--hm-muted)]">
                  暂无待开启 SSH 的节点
                </div>
              ) : (
                <div className="grid grid-cols-1 md:grid-cols-2 gap-2 md:max-h-56 md:overflow-y-auto md:pr-0.5">
                  {classified.eligible.map((item) => {
                    const h = item.host;
                    const checked = selectedIds.includes(h.id);
                    return (
                      <div
                        key={h.id}
                        className={`p-3 md:p-2.5 min-h-[56px] md:min-h-0 rounded-[14px] border flex items-center justify-between gap-2.5 transition ${
                          checked
                            ? 'border-hm-accent/45 bg-hm-accent/10'
                            : 'hm-card-subtle hover:border-[var(--hm-border-strong)]'
                        }`}
                      >
                        <div className="flex items-center gap-2.5 min-w-0 flex-1">
                          <div className="shrink-0">
                            <Checkbox
                              size="sm"
                              label=""
                              aria-label={`选择节点 ${h.name} 开启 SSH`}
                              checked={checked}
                              onChange={() => toggleId(h.id)}
                            />
                          </div>
                          <div
                            onClick={() => toggleId(h.id)}
                            className="min-w-0 flex-1 cursor-pointer select-none"
                          >
                            <div className="flex items-center gap-1.5">
                              <span
                                className={`size-2 rounded-full shrink-0 ${
                                  item.online
                                    ? 'bg-hm-positive'
                                    : 'bg-[#8E8E93]/60'
                                }`}
                              />
                              <span className="font-medium text-sm md:text-xs text-[var(--hm-text)] truncate">{h.name}</span>
                            </div>
                            <div className="text-[11px] md:text-[10px] text-[var(--hm-muted)] font-mono pl-3.5 truncate mt-0.5">
                              {h.actual_listen
                                ? `复用 ${h.actual_listen}`
                                : h.inbound?.enabled
                                  ? `复用 :${h.inbound.listen_port || defaultPort}`
                                  : openInboundIfNeeded
                                    ? `开启入站 :${defaultPort}`
                                    : '未开启入站'}
                            </div>
                          </div>
                        </div>
                        {!item.online && (
                          <StatusPill tone="neutral" className="text-[10px] px-2 py-0">离线</StatusPill>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}
            </div>

            {classified.needMigrate.length > 0 && (
              <div className="space-y-2">
                <div className="text-[11px] font-medium text-hm-warn">
                  需先单独开启入站监听的节点（{classified.needMigrate.length} 台）
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {classified.needMigrate.map((item) => (
                    <button
                      key={item.host.id}
                      type="button"
                      onClick={() => {
                        onClose();
                        onSelectHost?.(item.host.id);
                      }}
                      className="hm-pill-btn h-7 mobile:min-h-[36px] px-2.5 !bg-hm-caution/12 !border-hm-caution/30 !text-hm-warn hover:!bg-hm-caution/20 text-[11px]"
                    >
                      <span>{item.host.name}</span>
                      <ArrowRight className="w-3 h-3 shrink-0" />
                    </button>
                  ))}
                </div>
              </div>
            )}

            {(classified.alreadyEnabled.length > 0 || classified.forbidden.length > 0) && (
              <div className="pt-2.5 border-t border-[var(--hm-border)] space-y-2 text-[11px] text-[var(--hm-muted)]">
                <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5">
                  {classified.alreadyEnabled.length > 0 && (
                    <span>已开启 SSH：{classified.alreadyEnabled.length} 台</span>
                  )}
                  {classified.forbidden.length > 0 && (
                    <button
                      type="button"
                      onClick={() => setShowForbiddenList((v) => !v)}
                      title={classified.forbidden.map((x) => `${x.item.host.name} (${x.reason})`).join('、')}
                      className="inline-flex items-center gap-1 text-[var(--hm-muted)] hover:text-[var(--hm-text)] mobile:min-h-[32px] transition"
                    >
                      <span>不支持：{classified.forbidden.length} 台</span>
                      {showForbiddenList ? <ChevronUp className="w-3.5 h-3.5" /> : <ChevronDown className="w-3.5 h-3.5" />}
                    </button>
                  )}
                </div>
                {showForbiddenList && classified.forbidden.length > 0 && (
                  <div className="p-3 hm-card-subtle space-y-1.5">
                    {classified.forbidden.map((x) => (
                      <div key={x.item.host.id} className="flex items-center justify-between gap-2">
                        <span className="truncate text-[var(--hm-text)]">{x.item.host.name}</span>
                        <StatusPill tone="neutral" className="text-[10px]">{x.reason}</StatusPill>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}
          </>
        )}
      </div>
    </Sheet>
  );
};
