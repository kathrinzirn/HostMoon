import { useEffect, useMemo, useState } from 'react';
import { ArrowLeftRight, RefreshCw, Route, Search, X } from 'lucide-react';
import { apiFetch, fmtTime } from '../../api';
import { pickDefaultSource } from '../../utils/continents';
import {
  globalTraceKey, globalTracePeers, globalTraceTaskCount, updateGlobalTraceSelection,
  type GlobalTraceEndpoint, type GlobalTraceFamily, type GlobalTraceLink, type GlobalTraceSnapshot,
} from '../../utils/networkGlobalTrace';
import { formatFamilyLabel } from '../../utils/networkLabels';
import { SegmentedControl } from '../SegmentedControl';
import { SelectDropdown } from '../SelectDropdown';
import { Checkbox, Switch } from '../ui/GlassControls';
import { GlassButton, GlassInput } from '../ui/GlassPrimitives';
import { notify, StatusPill } from '../ui/GlassSurface';

const SETTINGS_PATH = '/api/v1/settings/global-trace';

interface GlobalTraceSettingsProps {
  initialSourceId?: string;
  initialTargetId?: string;
  initialFamily?: string;
  onSaved?: () => void;
}

interface Draft {
  enabled: boolean;
  hours: string;
  selected: Map<string, GlobalTraceLink>;
}

function EndpointInfo({ endpoint }: { endpoint?: GlobalTraceEndpoint }) {
  return (
    <span className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 text-[11px] leading-relaxed text-[var(--hm-muted)]">
      <span className="min-w-0">
        {endpoint?.private ? '内网入口' : endpoint?.native_ipv6 ? '原生 IPv6 入口' : endpoint?.nat ? '入口及映射端口' : '入口'} <span className="font-mono break-all">{endpoint?.inbound || '未配置'}</span>
      </span>
      <span className="min-w-0">
        出口 <span className="font-mono break-all">{endpoint?.egress || '未知'}</span>
      </span>
      {endpoint?.native_ipv6 && <span className="text-hm-accent">网卡与控制连接地址一致</span>}
      {(endpoint?.nat || endpoint?.mismatch) && (
        <span className="text-hm-warn">{endpoint.nat && 'NAT · '}{endpoint.mismatch ? '入出口地址不同' : '入出口地址可能不同'}</span>
      )}
    </span>
  );
}

export function GlobalTraceSettings({ initialSourceId, initialTargetId, initialFamily, onSaved }: GlobalTraceSettingsProps) {
  const [snapshot, setSnapshot] = useState<GlobalTraceSnapshot | null>(null);
  const [reload, setReload] = useState(0);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [sourceId, setSourceId] = useState('');
  const [family, setFamily] = useState<GlobalTraceFamily>(initialFamily?.toLowerCase() === 'ipv6' ? 'ipv6' : 'ipv4');
  const [search, setSearch] = useState('');

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError('');
    apiFetch<GlobalTraceSnapshot>(SETTINGS_PATH, { cache: 'no-store', signal: controller.signal })
      .then((next) => {
        if (controller.signal.aborted) return;
        setSnapshot(next);
        setDraft(null);
        setConflict(false);
      })
      .catch((err) => {
        if (!controller.signal.aborted) setError(err.message || '无法读取双向路由配置');
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [reload]);

  const config = snapshot?.config;
  const saved = useMemo<Draft>(() => ({
    enabled: !!config?.enabled,
    hours: String(config?.interval_hours || 24),
    selected: updateGlobalTraceSelection(new Map(), config?.links || [], true),
  }), [config]);
  const form = draft ?? saved;
  const { enabled, hours, selected } = form;
  const dirty = enabled !== saved.enabled || Number(hours) !== Number(saved.hours) ||
    selected.size !== saved.selected.size || [...selected.keys()].some((key) => !saved.selected.has(key));
  const validHours = Number.isInteger(Number(hours)) && Number(hours) >= 1 && Number(hours) <= 168;
  const busy = loading || saving;
  const readOnly = busy || conflict;
  const needsSelection = enabled && selected.size === 0;
  const canSave = dirty && validHours && !needsSelection && !readOnly;

  const nodes = useMemo(() => new Map((snapshot?.nodes || []).map((n) => [n.id, n])), [snapshot]);
  const candidates = useMemo(() => new Map((snapshot?.candidates || []).map((c) => [globalTraceKey(c), c])), [snapshot]);
  const requestedSource = sourceId || initialSourceId;
  const source = requestedSource ? nodes.get(requestedSource) : pickDefaultSource(snapshot?.nodes || []);
  const target = source?.id === initialSourceId ? initialTargetId : undefined;
  const peers = useMemo(() => globalTracePeers(candidates, nodes, source?.id || '', family, search, target),
    [candidates, nodes, source, family, search, target]);
  const available = peers.filter(({ candidate }) => !candidate.reason);
  const checkedCount = available.filter(({ key }) => selected.has(key)).length;
  const nodeName = (id: string) => nodes.get(id)?.name || id;

  function update(changes: Partial<Draft>) {
    setDraft({ ...form, ...changes });
    if (!conflict) setError('');
  }

  async function save() {
    if (!config || !canSave) return;
    setSaving(true);
    setError('');
    try {
      const next = await apiFetch<GlobalTraceSnapshot>(SETTINGS_PATH, {
        method: 'PUT',
        body: JSON.stringify({
          revision: config.revision, enabled, interval_hours: Number(hours), links: [...selected.values()],
        }),
      });
      setSnapshot(next);
      setDraft(null);
      notify.success('双向路由配置已保存');
    } catch (err: any) {
      if (err.status === 409) {
        setConflict(true);
        setError('配置已被更新，本次修改未保存。重新读取会丢弃当前草稿，请核对后再修改。');
      } else {
        setError(err.message || '保存双向路由配置失败');
      }
      return;
    } finally {
      setSaving(false);
    }
    onSaved?.();
  }

  return (
    <section className="hm-card @container/trace min-w-0 p-4 sm:p-5 space-y-3 text-xs text-[var(--hm-text)]" aria-busy={busy}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <Route className="size-4 shrink-0 text-hm-accent" />
          <h3 className="text-sm font-semibold">全球网络双向路由</h3>
          {config && <StatusPill tone={enabled ? 'ok' : 'neutral'}>{enabled ? '定时采集' : '仅手动采集'}</StatusPill>}
        </div>
        {config && (
          <div className="flex flex-wrap items-center gap-3">
            <Switch size="sm" label="定时采集" checked={enabled} disabled={readOnly} onChange={(v) => update({ enabled: v })} />
            <label className="inline-flex items-center gap-1.5 text-[var(--hm-muted)]">
              每
              <input
                className="hm-input w-[68px] h-8 pl-2 font-mono tabular-nums"
                type="number" inputMode="numeric" min={1} max={168} step={1}
                aria-label="采集间隔（小时）" aria-invalid={!validHours}
                value={hours} disabled={readOnly} onChange={(e) => update({ hours: e.target.value })}
              />
              小时
            </label>
          </div>
        )}
      </div>

      {!config && loading && <div role="status" className="text-[var(--hm-muted)]">正在读取链路和采集配置…</div>}
      {config && (
        <>
          {!validHours && <p role="alert" className="text-hm-error">采集间隔须为 1 至 168 之间的整数。</p>}
          <p className="text-[11.5px] leading-relaxed text-[var(--hm-muted)]">
            仅采集已选直连链路的可用方向。关闭定时后仍可在链路详情手动采集。最大跳数、每跳发包数和历史留存天数与中国四网共用。
            出口为控制端当前观测到的同地址族 IP，实际业务出口可能不同。
          </p>
          {(source?.[family].private || peers.some(peer => peer.node[family].private)) && (
            <p className="text-[11.5px] leading-relaxed text-hm-warn">
              跨网追踪 NAT 节点时，请在该主机的入站设置中核对「映射地址」和「外网映射端口」。内网地址可能只在本地可达。
            </p>
          )}
          <div className="grid min-w-0 grid-cols-1 gap-4 @[740px]/trace:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
            <div className="min-w-0 space-y-2.5">
              <div className="flex flex-wrap items-center gap-2">
                <SelectDropdown
                  prefix="中心节点" title="选择中心节点" sheetTitle="选择中心节点" searchable
                  className="min-w-0 flex-[1_1_205px]" disabled={!nodes.size || busy}
                  value={source?.id || ''} placeholder={nodes.size ? '请选择' : '暂无节点'}
                  options={[...nodes.values()].map((node) => ({
                    value: node.id,
                    label: node.name || node.id,
                    sublabel: [node.iata, node.online ? '在线' : '离线', node[family]?.inbound].filter(Boolean).join(' · '),
                  }))}
                  onChange={(id) => { setSourceId(id); setSearch(''); }}
                />
                <SegmentedControl<GlobalTraceFamily>
                  aria-label="双向路由协议栈" value={family} onChange={setFamily}
                  options={[{ value: 'ipv4', label: 'IPv4' }, { value: 'ipv6', label: 'IPv6' }]}
                />
              </div>
              {source && (
                <div className="hm-card-subtle px-3 py-2">
                  <EndpointInfo endpoint={source[family]} />
                  {source[family]?.reason && <p className="text-hm-warn">{source[family].reason}</p>}
                </div>
              )}
              {target && source && !candidates.has(globalTraceKey({ a: source.id, b: target, family })) && (
                <p className="text-hm-warn">详情中的对端不在当前协议栈的直连候选中。</p>
              )}
              <div className="flex flex-wrap items-center justify-between gap-2">
                <GlassInput
                  size="sm" className="min-w-0 flex-[1_1_180px]" start={<Search />}
                  aria-label="搜索对端" placeholder="名称、IATA 或地址" clearLabel="清空对端搜索"
                  value={search} onValueChange={setSearch}
                />
                <Checkbox
                  size="sm" label={`全选可用 (${checkedCount}/${available.length})`}
                  aria-label="全选当前筛选的可用链路" disabled={readOnly || !available.length}
                  checked={available.length > 0 && checkedCount === available.length}
                  indeterminate={checkedCount > 0 && checkedCount < available.length}
                  onChange={(v) => update({ selected: updateGlobalTraceSelection(selected, available.map((p) => p.candidate), v) })}
                />
              </div>
              <div
                key={JSON.stringify([source?.id, family, search])}
                className="max-h-[min(36dvh,20rem)] overflow-y-auto rounded-xl border border-[var(--hm-border)] divide-y divide-[var(--hm-border)]"
              >
                {peers.length === 0 && (
                  <p className="text-center text-[var(--hm-muted)] p-5">
                    {!nodes.size ? '暂无可用于直连互测的节点。'
                      : !source ? '原中心节点已不可用，请另选中心节点。'
                      : search.trim() ? '没有匹配的对端' : '当前没有直连对端，请先配置节点间互测。'}
                  </p>
                )}
                {peers.map(({ key, node, candidate }) => {
                  const checked = selected.has(key);
                  const disabled = readOnly || !!candidate.reason;
                  return (
                    <label
                      key={key}
                      className={`flex items-start gap-2.5 px-3 py-2.5 ${checked ? 'bg-hm-accent/8' : ''} ${disabled ? 'cursor-not-allowed' : 'cursor-pointer hover:bg-hm-accent/5'}`}
                    >
                      <Checkbox
                        className="mt-0.5" size="sm" checked={checked} disabled={disabled}
                        aria-label={`${source?.name} 与 ${nodeName(node.id)} 的 ${formatFamilyLabel(family)} 双向路由`}
                        onChange={(v) => update({ selected: updateGlobalTraceSelection(selected, [candidate], v) })}
                      />
                      <span className="min-w-0 flex-1 space-y-0.5 [overflow-wrap:anywhere]">
                        <span className="flex flex-wrap items-center gap-1.5">
                          <span className="font-medium">{nodeName(node.id)}</span>
                          {!node.online && <StatusPill tone="neutral" className="text-[10px]">离线</StatusPill>}
                          {target === node.id && <StatusPill tone="info" className="text-[10px]">当前对端</StatusPill>}
                        </span>
                        <EndpointInfo endpoint={node[family]} />
                        {(candidate.reason || candidate.warning) && (
                          <span className="block text-[11px] text-hm-warn">
                            {candidate.reason ? `不可选 · ${candidate.reason}` : candidate.warning}
                          </span>
                        )}
                      </span>
                    </label>
                  );
                })}
              </div>
            </div>

            <div className="min-w-0 space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-1">
                <h4 aria-live="polite" className="font-semibold tabular-nums">
                  已选 {selected.size} 条链路 · 预计 {globalTraceTaskCount(selected, candidates)} 个单向任务
                </h4>
                <GlassButton size="sm" material="clear" disabled={!selected.size || readOnly} onClick={() => update({ selected: new Map() })}>
                  清空全部
                </GlassButton>
              </div>
              {!selected.size ? (
                <div className="hm-card-subtle p-5 text-center text-[var(--hm-muted)] leading-relaxed">
                  <ArrowLeftRight className="size-5 mx-auto mb-2 opacity-60" />
                  选择中心节点，再勾选一个或多个对端。切换中心或协议栈会保留已选链路。
                </div>
              ) : (
                <ul className="max-h-[min(30dvh,16rem)] @[740px]/trace:max-h-[min(48dvh,26rem)] overflow-y-auto divide-y divide-[var(--hm-border)]">
                  {[...selected].map(([key, link]) => {
                    const candidate = candidates.get(key);
                    const reason = candidate ? candidate.reason : '已不在直连候选中';
                    const title = `${nodeName(link.a)} ↔ ${nodeName(link.b)}`;
                    return (
                      <li key={key} className="flex items-center gap-2 py-1.5">
                        <StatusPill tone={reason ? 'warn' : 'neutral'} className="text-[10px] px-1.5">{formatFamilyLabel(link.family)}</StatusPill>
                        <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                          {title}
                          {reason && <p className="text-[11px] text-hm-warn">暂不可用 · {reason}</p>}
                          {!reason && candidate?.warning && <p className="text-[11px] text-hm-warn">{candidate.warning}</p>}
                        </div>
                        <button
                          type="button" aria-label={`移除 ${title} ${formatFamilyLabel(link.family)}`} disabled={readOnly}
                          className="size-8 mobile:size-10 shrink-0 grid place-items-center rounded-full text-[var(--hm-muted)] hover:bg-hm-negative/10 hover:text-hm-error"
                          onClick={() => update({ selected: updateGlobalTraceSelection(selected, [link], false) })}
                        >
                          <X className="size-4" />
                        </button>
                      </li>
                    );
                  })}
                </ul>
              )}
            </div>
          </div>
        </>
      )}
      {needsSelection && <p role="alert" className="text-hm-warn">请至少选择一条链路，或关闭定时采集后再保存。</p>}
      {error && <p role="alert" className="text-hm-error [overflow-wrap:anywhere]">{error}</p>}
      <div className="flex flex-wrap items-center justify-end gap-2 border-t border-[var(--hm-border)] pt-3">
        {config && (
          <span className="mr-auto text-[11px] text-[var(--hm-muted)]">
            {dirty ? '有未保存的修改' : config.updated_at && !config.updated_at.startsWith('0001-') ? `上次更新 ${fmtTime(config.updated_at)}` : ''}
          </span>
        )}
        {dirty && !conflict ? (
          <GlassButton size="sm" material="clear" disabled={busy} onClick={() => { setDraft(null); setError(''); }}>
            撤销修改
          </GlassButton>
        ) : (
          <GlassButton
            size="sm" material="clear" icon={<RefreshCw className={loading ? 'animate-spin' : ''} />} iconPosition="start"
            disabled={busy} onClick={() => setReload((n) => n + 1)}
          >
            {conflict ? '丢弃草稿并重新读取' : '重新读取'}
          </GlassButton>
        )}
        {config && (
          <GlassButton size="sm" material="tinted" className="hm-primary" disabled={!canSave} onClick={save}>
            {saving ? '保存中…' : '保存双向路由'}
          </GlassButton>
        )}
      </div>
    </section>
  );
}
