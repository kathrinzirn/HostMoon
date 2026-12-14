import { useEffect, useMemo, useState } from 'react';
import { ArrowLeftRight, RefreshCw, Route, Search, X } from 'lucide-react';
import { apiFetch, fmtTime } from '../../api';
import { pickDefaultSource } from '../../utils/continents';
import {
  canChoosePublicEgress, canonicalGlobalTraceLink, globalTraceCandidateForProtocol, globalTraceInboundAddress, globalTraceKey,
  globalTraceOptionsChanged, globalTracePeers, globalTracePreviewQuery, globalTraceTaskCount,
  selectedGlobalTraceLinks, updateGlobalTraceSelection, validGlobalTracePort,
  type GlobalTraceConfig, type GlobalTraceEndpoint, type GlobalTraceFamily, type GlobalTraceLink,
  type GlobalTracePeer, type GlobalTraceSnapshot,
} from '../../utils/networkGlobalTrace';
import { formatFamilyLabel } from '../../utils/networkLabels';
import { RetryableLazy } from '../ErrorBoundary';
import { SegmentedControl } from '../SegmentedControl';
import { SelectDropdown } from '../SelectDropdown';
import { Checkbox, Switch } from '../ui/GlassControls';
import { GlassButton, GlassInput } from '../ui/GlassPrimitives';
import { notify, StatusPill } from '../ui/GlassSurface';
import { GlobalTraceLinkEditor } from './GlobalTraceLinkEditor';

const SETTINGS_PATH = '/api/v1/settings/global-trace';
const CONFLICT = '配置有更新，草稿未保存。请核对后重新读取。';
const loadGlobe = () => import('./GlobalTraceGlobe');

interface GlobalTraceSettingsProps {
  initialSourceId?: string;
  initialTargetId?: string;
  initialFamily?: string;
  onSaved?: () => void;
}

interface Draft {
  enabled: boolean;
  hours: string;
  selection: Map<string, GlobalTraceLink>;
  options: Map<string, GlobalTraceLink>;
  publicEgress: Set<string>;
}

function draftFromConfig(config?: GlobalTraceConfig): Draft {
  const selection = updateGlobalTraceSelection(new Map(), config?.links || [], true);
  return {
    enabled: !!config?.enabled,
    hours: String(config?.interval_hours || 24),
    selection,
    options: selection,
    publicEgress: new Set(config?.public_egress_host_ids || []),
  };
}

function EndpointInfo({ endpoint, useEgress, addressOnly }: {
  endpoint: GlobalTraceEndpoint;
  useEgress: boolean;
  addressOnly?: boolean;
}) {
  const inbound = addressOnly ? globalTraceInboundAddress(endpoint.inbound) : endpoint.inbound;
  const entry = endpoint.native_ipv6 ? '原生 IPv6' : endpoint.private ? '内网入口' : endpoint.nat ? 'NAT 入口'
    : endpoint.inbound && endpoint.egress && !endpoint.mismatch ? '出入口' : '入口';
  const observation = endpoint.egress_source === 'probe' ? '独立探测' : '控制连接';
  return (
    <span className="flex flex-wrap items-baseline gap-x-2.5 gap-y-0.5 text-[11px] leading-relaxed text-[var(--hm-muted)]">
      <span className="min-w-0" title={endpoint.native_ipv6 ? '网卡与控制连接地址一致' : undefined}>
        {entry} <span className="font-mono break-all">{inbound || '未配置'}</span>
      </span>
      {(useEgress || (endpoint.egress && (endpoint.mismatch || !endpoint.inbound))) && (
        <span className={`min-w-0 ${useEgress ? 'text-hm-accent' : 'text-hm-warn'}`}
          title={endpoint.egress ? `出口来源 · ${observation}` : '采集时获取公网出口'}>
          {useEgress ? '公网出口' : '出口'} <span className="font-mono break-all">{endpoint.egress || '待采集'}</span>
          {useEgress && !addressOnly && endpoint.egress_port ? ` · 默认端口 ${endpoint.egress_port}` : ''}
        </span>
      )}
      {endpoint.mismatch && !useEgress && <span className="text-hm-warn">出入口不同</span>}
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
  const [panel, setPanel] = useState<'peers' | 'selected'>('peers');
  const [preview, setPreview] = useState<{ query: string; data?: GlobalTraceSnapshot; error?: string } | null>(null);
  const [retry, setRetry] = useState(0);
  const [feedback, setFeedback] = useState('');

  useEffect(() => {
    if (!feedback) return;
    const timer = window.setTimeout(() => setFeedback(''), 2000);
    return () => window.clearTimeout(timer);
  }, [feedback]);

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
        setFeedback('');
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
  const saved = useMemo(() => draftFromConfig(config), [config]);
  const form = draft ?? saved;
  const { enabled, hours, selection, options, publicEgress } = form;
  const selected = useMemo(() => selectedGlobalTraceLinks(selection, options), [selection, options]);
  const query = globalTracePreviewQuery(saved.publicEgress, publicEgress);

  // 预览只替换节点与候选，不覆盖用户手中的版本、定时策略或已选链路。
  useEffect(() => {
    setPreview(null);
    if (!query || !config || conflict) return;
    const controller = new AbortController();
    const timer = window.setTimeout(async () => {
      try {
        const data = await apiFetch<GlobalTraceSnapshot>(`${SETTINGS_PATH}?${query}`, {
          cache: 'no-store', signal: controller.signal,
        });
        if (controller.signal.aborted) return;
        if (data.config.revision !== config.revision) {
          setConflict(true);
          setError(CONFLICT);
          return;
        }
        setPreview({ query, data });
      } catch (err: any) {
        if (!controller.signal.aborted) setPreview({ query, error: err.message || '预览失败' });
      }
    }, 160);
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [query, config, retry, conflict]);

  const result = preview?.query === query ? preview : null;
  const current = result?.data ?? snapshot;
  const pending = !!query && !result?.data;
  const changed = (key: string, link: GlobalTraceLink) =>
    !saved.selection.has(key) || globalTraceOptionsChanged(link, saved.selection.get(key));
  const dirty = !!query || enabled !== saved.enabled || Number(hours) !== Number(saved.hours) ||
    selected.size !== saved.selection.size || [...selected].some(([key, link]) => changed(key, link));
  const invalidPort = [...selected.values()].find(link => !validGlobalTracePort(link.a_port) || !validGlobalTracePort(link.b_port));
  const validHours = Number.isInteger(Number(hours)) && Number(hours) >= 1 && Number(hours) <= 168;
  const busy = loading || saving;
  const readOnly = busy || conflict;
  const needsSelection = enabled && selected.size === 0;
  const nodes = useMemo(() => new Map((current?.nodes || []).map((n) => [n.id, n])), [current]);
  // 等待出口预览时保留最后一次确认的线型，保存仍以新预览为准。
  const candidates = useMemo(() => new Map((current?.candidates || []).map(c => {
    const key = globalTraceKey(c);
    return [key, globalTraceCandidateForProtocol(c, nodes, options.get(key)?.protocol)];
  })), [current, nodes, options]);
  const waitingForPreview = (link: GlobalTraceLink) => pending && link.family === 'ipv4' &&
    (publicEgress.has(link.a) !== saved.publicEgress.has(link.a) || publicEgress.has(link.b) !== saved.publicEgress.has(link.b));
  const invalidNewSelection = !pending && [...selected].some(([key, link]) =>
    changed(key, link) && (!candidates.has(key) || candidates.get(key)?.reason));
  const canSave = dirty && validHours && !needsSelection && !readOnly && !pending && !invalidNewSelection && !invalidPort;
  const requestedSource = sourceId || initialSourceId;
  const source = requestedSource ? nodes.get(requestedSource) : pickDefaultSource(current?.nodes || []);
  const target = source?.id === initialSourceId ? initialTargetId : undefined;
  const peers = useMemo(() => globalTracePeers(candidates, nodes, source?.id || '', family, search, target),
    [candidates, nodes, source, family, search, target]);
  const available = peers.filter(({ candidate }) => !candidate.reason);
  const checkedCount = available.filter(({ key }) => selected.has(key)).length;
  const nodeName = (id: string) => nodes.get(id)?.name || id;
  const usesEgress = (id: string) => family === 'ipv4' && !!nodes.get(id)?.ipv4.use_public_egress;

  function update(changes: Partial<Draft>) {
    setDraft({ ...form, ...changes });
    setFeedback('');
    if (!conflict) setError('');
  }

  function switchSource(id: string) {
    setSourceId(id);
    setSearch('');
    setPanel('peers');
    setFeedback('');
  }

  function changeEgress(id: string, on: boolean) {
    const next = new Set(publicEgress);
    if (on) next.add(id); else next.delete(id);
    update({ publicEgress: next });
  }

  function editLink(link: GlobalTraceLink) {
    update({ options: new Map(options).set(globalTraceKey(link), link) });
  }

  function togglePeer({ key, candidate, node }: GlobalTracePeer, fromGlobe = false) {
    const checked = !selected.has(key);
    if (readOnly || (checked && candidate.reason)) return;
    update({ selection: updateGlobalTraceSelection(selection, [candidate], checked) });
    if (fromGlobe) setFeedback(`${checked ? '已添加' : '已移除'} · ${nodeName(node.id)}`);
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
          public_egress_host_ids: [...publicEgress].sort(),
        }),
      });
      const refreshed = draftFromConfig(next.config);
      if (refreshed.selection.size !== selected.size || [...selected].some(([key, link]) =>
        !refreshed.selection.has(key) || globalTraceOptionsChanged(link, refreshed.selection.get(key)))) {
        setConflict(true);
        setError('控制面返回的链路设置不一致。草稿已保留，请核对版本后重新读取。');
        return;
      }
      setSnapshot(next);
      // 未勾选的设置只留在本次编辑中，不能随本次保存写入或在保存其他链路时丢失。
      const remaining = [...options].filter(([key, link]) => !selected.has(key) && globalTraceOptionsChanged(link));
      setDraft(remaining.length ? { ...refreshed, options: new Map([...remaining, ...refreshed.selection]) } : null);
      setFeedback('');
      notify.success('双向路由配置已保存');
    } catch (err: any) {
      if (err.status === 409) {
        setConflict(true);
        setError(CONFLICT);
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
    <section className="hm-card @container/trace min-w-0 p-3.5 sm:p-4 space-y-3 text-xs text-[var(--hm-text)]" aria-busy={busy}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <Route className="size-4 shrink-0 text-hm-accent" />
          <h3 className="text-sm font-semibold">双向路由</h3>
        </div>
        {config && (
          <div className="flex flex-wrap items-center gap-3">
            <Switch size="sm" label="定时采集" checked={enabled} disabled={readOnly}
              onChange={(v) => update({ enabled: v, hours: validHours ? hours : saved.hours })} />
            {enabled && (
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
            )}
          </div>
        )}
      </div>

      {!config && loading && <div role="status" className="text-[var(--hm-muted)]">加载中…</div>}
      {config && (
        <>
          {!validHours && <p role="alert" className="text-hm-error">请输入 1–168 的整数小时。</p>}
          <div className="grid min-w-0 grid-cols-1 gap-3 @[620px]/trace:grid-cols-[minmax(0,1fr)_clamp(306px,43%,460px)] @[780px]/trace:gap-4">
            <div className="relative min-w-0 min-h-[clamp(306px,100cqw,396px)] @[620px]/trace:min-h-[401px] rounded-xl overflow-hidden border border-[var(--hm-border)] bg-[#F3F6FA] dark:bg-[#091523]">
              <RetryableLazy loader={loadGlobe} errorLabel="双向路由地球图"
                fallback={<p className="absolute inset-0 grid place-items-center text-[var(--hm-muted)]">正在加载地球图…</p>}
                props={{ source, peers, selected, disabled: readOnly, onSource: switchSource, feedback,
                  onToggle: (peer: GlobalTracePeer) => togglePeer(peer, true) }} />
            </div>

            <div className="min-w-0 flex flex-col gap-2.5">
              <div className="flex flex-wrap items-center gap-2">
                <SelectDropdown
                  prefix="中心" title="选择中心节点" sheetTitle="选择中心节点" searchable
                  className="min-w-0 flex-[1_1_165px]" disabled={!nodes.size || busy}
                  value={source?.id || ''} placeholder={nodes.size ? '请选择' : '暂无节点'}
                  options={[...nodes.values()].map((node) => ({
                    value: node.id,
                    label: node.name || node.id,
                    sublabel: [node.iata, node.online ? '在线' : '离线', node[family]?.inbound].filter(Boolean).join(' · '),
                  }))}
                  onChange={switchSource}
                />
                <SegmentedControl<GlobalTraceFamily>
                  aria-label="双向路由协议栈" value={family}
                  onChange={(value) => { setFamily(value); setPanel('peers'); setFeedback(''); }}
                  options={[{ value: 'ipv4', label: 'IPv4' }, { value: 'ipv6', label: 'IPv6' }]}
                />
              </div>
              {source && (
                <div className="hm-card-subtle px-3 py-2 space-y-1">
                  <EndpointInfo endpoint={source[family]} useEgress={usesEgress(source.id)} />
                  {source[family]?.reason && !(pending && family === 'ipv4') && <p className="text-hm-warn text-[11px]">{source[family].reason}</p>}
                  {family === 'ipv4' && canChoosePublicEgress(source, saved.publicEgress) && (
                    <div className="border-t border-[var(--hm-border)] pt-2 mt-1.5">
                      <Switch size="sm" label="反向路由追踪使用公网出口"
                        checked={publicEgress.has(source.id)} disabled={readOnly}
                        onChange={(on) => changeEgress(source.id, on)} />
                    </div>
                  )}
                </div>
              )}
              {target && source && !candidates.has(globalTraceKey({ a: source.id, b: target, family })) && (
                <p className="text-hm-warn">当前对端无该协议栈直连链路。</p>
              )}
              <SegmentedControl<'peers' | 'selected'> fill aria-label="双向路由链路菜单"
                value={panel} onChange={setPanel} options={[
                  { value: 'peers', label: `对端 · ${peers.length}` },
                  { value: 'selected', label: `全部已选 · ${selected.size}` },
                ]} />

              {panel === 'peers' ? (
                <>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <GlassInput
                      size="sm" className="min-w-0 flex-[1_1_142px]" start={<Search />}
                      aria-label="搜索对端" placeholder="名称、IATA 或地址" clearLabel="清空对端搜索"
                      value={search} onValueChange={(value) => { setSearch(value); setFeedback(''); }}
                    />
                    <Checkbox
                      size="sm" label={`全选 (${checkedCount}/${available.length})`}
                      aria-label="全选当前筛选的可用链路" disabled={readOnly || !available.length}
                      checked={available.length > 0 && checkedCount === available.length}
                      indeterminate={checkedCount > 0 && checkedCount < available.length}
                      onChange={(v) => update({ selection: updateGlobalTraceSelection(selection, available.map((p) => p.candidate), v) })}
                    />
                  </div>
                  <div key={JSON.stringify([source?.id, family, search])}
                    className="flex-auto h-[clamp(210px,28dvh,306px)] overflow-y-auto rounded-xl border border-[var(--hm-border)] divide-y divide-[var(--hm-border)]">
                    {peers.length === 0 && (
                      <p className="text-center text-[var(--hm-muted)] p-5">
                        {!nodes.size ? '暂无直连节点'
                          : !source ? '请重新选择中心节点'
                          : search.trim() ? '无匹配对端' : '请先配置节点互测'}
                      </p>
                    )}
                    {peers.map((peer) => {
                      const { key, node, candidate } = peer;
                      const link = options.get(key) ?? canonicalGlobalTraceLink(candidate);
                      const checked = selected.has(key);
                      const disabled = readOnly || (!!candidate.reason && !checked);
                      return (
                        <div key={key} className={checked ? 'bg-hm-accent/8' : undefined}>
                          <GlobalTraceLinkEditor link={link}
                            candidate={candidate} nodes={nodes} centerId={source?.id} checked={checked} readOnly={readOnly} onChange={editLink}>
                            <label className={`flex min-w-0 flex-1 items-start gap-2.5 pl-2.5 pr-1 py-2 ${disabled ? 'cursor-not-allowed' : 'cursor-pointer hover:bg-hm-accent/5'}`}>
                              <Checkbox className="mt-0.5" size="sm" checked={checked} disabled={disabled}
                                aria-label={`${source?.name} 与 ${nodeName(node.id)} 的 ${formatFamilyLabel(family)} 双向路由`}
                                onChange={() => togglePeer(peer)} />
                              <span className="min-w-0 flex-1 space-y-0.5 [overflow-wrap:anywhere]">
                                <span className="flex flex-wrap items-center gap-1.5">
                                  <span className="font-medium">{nodeName(node.id)}</span>
                                  {!node.online && <StatusPill tone="neutral" className="text-[10px]">离线</StatusPill>}
                                  {target === node.id && <StatusPill tone="info" className="text-[10px]">当前对端</StatusPill>}
                                </span>
                                <EndpointInfo endpoint={node[family]} useEgress={usesEgress(node.id)} addressOnly={globalTraceOptionsChanged(link)} />
                                {!waitingForPreview(candidate) && (candidate.reason || candidate.warning) && (
                                  <span className="block text-[11px] text-hm-warn">
                                    {candidate.reason ? `不可用 · ${candidate.reason}` : candidate.warning}
                                  </span>
                                )}
                              </span>
                            </label>
                          </GlobalTraceLinkEditor>
                        </div>
                      );
                    })}
                  </div>
                </>
              ) : (
                <>
                  {publicEgress.size > 0 && (
                    <details className="hm-card-subtle px-2.5 py-2">
                      <summary className="cursor-pointer text-hm-accent">反向使用公网出口 · {publicEgress.size} 台</summary>
                      <div className="max-h-32 overflow-y-auto mt-1">
                        {[...publicEgress].map(id => (
                          <div key={id} className="flex items-center gap-2 justify-between">
                            <span className="truncate">{nodeName(id)}{!nodes.has(id) && ' · 节点已失效'}</span>
                            <button type="button" aria-label={`关闭 ${nodeName(id)} 的公网出口追踪`} disabled={readOnly}
                              className="shrink-0 px-1 py-2 text-hm-error" onClick={() => changeEgress(id, false)}>
                              关闭
                            </button>
                          </div>
                        ))}
                      </div>
                    </details>
                  )}
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[var(--hm-muted)]">所有中心 · IPv4 和 IPv6</span>
                    <GlassButton size="sm" material="clear" disabled={!selected.size || readOnly} onClick={() => update({ selection: new Map() })}>
                      清空链路
                    </GlassButton>
                  </div>
                  {!selected.size ? (
                    <div className="hm-card-subtle grid content-center p-5 h-[clamp(210px,28dvh,306px)] text-center text-[var(--hm-muted)] leading-relaxed">
                      <ArrowLeftRight className="size-5 mx-auto mb-2 opacity-60" />
                      暂未选线
                    </div>
                  ) : (
                    <ul className="flex-auto h-[clamp(210px,28dvh,306px)] overflow-y-auto divide-y divide-[var(--hm-border)]">
                      {[...selected].map(([key, link]) => {
                        const candidate = candidates.get(key);
                        const reason = candidate ? candidate.reason : '直连已移除';
                        const title = source?.id === link.b ? `${nodeName(link.b)} ↔ ${nodeName(link.a)}` : `${nodeName(link.a)} ↔ ${nodeName(link.b)}`;
                        return (
                          <li key={key}>
                            <GlobalTraceLinkEditor link={link} candidate={candidate} nodes={nodes}
                              centerId={source?.id} checked readOnly={readOnly} onChange={editLink}>
                              <div className="min-w-0 flex flex-1 items-center gap-2 py-1.5">
                                <StatusPill tone={reason ? 'warn' : 'neutral'} className="text-[10px] px-1.5">{formatFamilyLabel(link.family)}</StatusPill>
                                <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                                  {title}
                                  {!waitingForPreview(link) && (reason || candidate?.warning) && (
                                    <p className="text-[11px] text-hm-warn">{reason ? `不可用 · ${reason}` : candidate?.warning}</p>
                                  )}
                                </div>
                                <button type="button" aria-label={`移除 ${title} ${formatFamilyLabel(link.family)}`} disabled={readOnly}
                                  className="size-8 mobile:size-10 shrink-0 grid place-items-center rounded-full text-[var(--hm-muted)] hover:bg-hm-negative/10 hover:text-hm-error"
                                  onClick={() => update({ selection: updateGlobalTraceSelection(selection, [link], false) })}>
                                  <X className="size-4" />
                                </button>
                              </div>
                            </GlobalTraceLinkEditor>
                          </li>
                        );
                      })}
                    </ul>
                  )}
                </>
              )}
            </div>
          </div>
        </>
      )}
      {needsSelection && <p role="alert" className="text-hm-warn">定时采集至少需要一条链路。</p>}
      {invalidPort && <p role="alert" className="text-hm-error">{nodeName(invalidPort.a)} ↔ {nodeName(invalidPort.b)} 的端口应为 1–65535 的整数或留空。</p>}
      {invalidNewSelection && <p role="alert" className="text-hm-warn">请检查已改链路的协议和出口设置，或移除不可用链路。</p>}
      {result?.error && (
        <div role="alert" className="flex flex-wrap items-center gap-2 text-hm-error">
          预览失败，已保留草稿。{result.error}
          <GlassButton size="sm" material="clear" onClick={() => setRetry(v => v + 1)}>重试预览</GlassButton>
        </div>
      )}
      {error && <p role="alert" className="text-hm-error [overflow-wrap:anywhere]">{error}</p>}
      <div className="flex flex-wrap items-center justify-end gap-2 border-t border-[var(--hm-border)] pt-3">
        {config && (
          <div className="mr-auto flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
            <h4 aria-live="polite" className="font-semibold tabular-nums">
              已选 {selected.size} 条 · {pending
                ? (result?.error || conflict ? '任务数待确认' : '预览中…')
                : `预计 ${globalTraceTaskCount(selected, candidates)} 个单向任务`}
              {dirty && <span className="ml-2 text-hm-warn font-normal text-[11px]">未保存</span>}
            </h4>
            <details className="text-[11px] leading-relaxed text-[var(--hm-muted)] open:basis-full">
              <summary className="cursor-pointer w-fit">配置说明</summary>
              <p className="mt-1">点线添加或移除，点节点切换中心。按可测方向计数，跳数、发包数和留存时间沿用四网设置。</p>
              <p>公网出口仅用于 IPv4 回程，不改入站映射。出口响应不能证明内网主机可达。</p>
              {config.updated_at && !config.updated_at.startsWith('0001-') && <p>上次保存 {fmtTime(config.updated_at)}</p>}
            </details>
          </div>
        )}
        {dirty && !conflict ? (
          <GlassButton size="sm" material="clear" disabled={busy} onClick={() => { setDraft(null); setError(''); setFeedback(''); }}>
            撤销修改
          </GlassButton>
        ) : (
          <GlassButton size="sm" material="clear" icon={<RefreshCw className={loading ? 'animate-spin' : ''} />} iconPosition="start"
            disabled={busy} onClick={() => setReload((n) => n + 1)}>
            {conflict ? '丢弃草稿并重读' : '重新读取'}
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
