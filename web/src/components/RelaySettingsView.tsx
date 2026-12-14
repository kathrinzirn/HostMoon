import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowRight,
  Lock,
  MoreHorizontal,
  Radio,
  RefreshCw,
  ShieldAlert,
  Trash2,
  Waypoints,
  Zap,
  CheckCircle2,
  X,
} from 'lucide-react';
import {
  GlassButton,
  GlassButtonGroup,
  GlassButtonGroupItem,
  GlassButtonGroupSeparator,
} from '@/components/ui/GlassPrimitives';
import { ConfirmGlassDialog, StatusPill, notify } from './ui/GlassSurface';
import { apiFetch, fmtLatency, fmtMs, latencyColor } from '../api';
import { RelayTopologyMap, RelayMapHost } from './RelayTopologyMap';
import {
  RelayRouteRuleItem,
  RelayRouteEvaluation,
  TransferIPFamilyOption,
  canonicalPairKey,
  buildLockedSubSegmentMap,
  formatTransferFamily,
  formatFamilyShort,
  getRuleSegmentFamily,
  getRuleSegmentEffectiveFamily,
} from '../utils/relayRoutes';
import { SegmentedControl } from './SegmentedControl';
import { BandwidthTestCard } from './BandwidthTestCard';
import { Sheet } from './ui/Sheet';
import { useIsMobile, useIsShortLandscape } from '../hooks/useMediaQuery';

interface RelaySettingsViewProps {
  hosts: any[];
  onlineHostIds: Set<string>;
  sourceHostId: string;
  onChangeSourceHostId: (hostId: string) => void;
  rules: RelayRouteRuleItem[];
  rulesStatus?: 'loading' | 'ready' | 'error';
  rulesError?: string;
  directLatencyByHostId: Record<string, { meanMs: number; lossPct: number }>;
  onRulesChanged: () => Promise<void>;
}

interface DiagCompareState {
  loading: boolean;
  direct?: any;
  relay?: any;
  error?: string;
}

export const RelaySettingsView: React.FC<RelaySettingsViewProps> = ({
  hosts,
  onlineHostIds,
  sourceHostId,
  onChangeSourceHostId,
  rules,
  rulesStatus = 'ready',
  rulesError = '',
  directLatencyByHostId,
  onRulesChanged,
}) => {
  const isMobile = useIsMobile();
  const isShortLandscape = useIsShortLandscape();
  const isCompactSheet = isMobile || isShortLandscape;

  const [focusRegion, setFocusRegion] = useState<'GLOBAL' | 'NA' | 'EU' | 'APAC'>('GLOBAL');
  const [editingPair, setEditingPair] = useState<{ hostAId: string; hostBId: string } | null>(null);
  const [pickedRelayId, setPickedRelayId] = useState('');
  const [segAFamily, setSegAFamily] = useState<TransferIPFamilyOption>('auto');
  const [segBFamily, setSegBFamily] = useState<TransferIPFamilyOption>('auto');
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState('');
  const [diag, setDiag] = useState<DiagCompareState>({ loading: false });
  const [evalInfo, setEvalInfo] = useState<RelayRouteEvaluation | null>(null);
  const [measuredByPair, setMeasuredByPair] = useState<Record<string, { directMs?: number; relayMs?: number }>>({});
  const [moreMenuOpen, setMoreMenuOpen] = useState(false);
  const [ruleActionSheet, setRuleActionSheet] = useState<RelayRouteRuleItem | null>(null);
  const [pendingDelete, setPendingDelete] = useState<{
    hostAId: string;
    hostBId: string;
    label: string;
    closeModal: boolean;
  } | null>(null);
  const evalSeqRef = useRef<number>(0);

  const mapHosts: RelayMapHost[] = useMemo(
    () =>
      hosts
        .filter((h) => h.kind === 'agent')
        .map((h) => ({
          id: h.id,
          name: h.name,
          iata: h.iata || '',
          region: h.region || '',
          lat: Number(h.lat) || 0,
          lon: Number(h.lon) || 0,
          online: h.status === 'online' || onlineHostIds.has(h.id),
          relayCapable: Boolean(h.inbound?.enabled && h.inbound?.relay_capable),
        })),
    [hosts, onlineHostIds]
  );

  const hostById = useMemo(() => {
    const m = new Map<string, RelayMapHost>();
    for (const h of mapHosts) m.set(h.id, h);
    return m;
  }, [mapHosts]);

  const sourceHost = hostById.get(sourceHostId) || mapHosts[0];

  const ruleByPair = useMemo(() => {
    const m = new Map<string, RelayRouteRuleItem>();
    for (const r of rules) {
      if (r.enabled) m.set(canonicalPairKey(r.host_a_id, r.host_b_id), r);
    }
    return m;
  }, [rules]);

  const subSegMap = useMemo(() => buildLockedSubSegmentMap(rules), [rules]);

  const relayCapableHosts = useMemo(
    () => mapHosts.filter((h) => h.relayCapable),
    [mapHosts]
  );

  const openPathModal = (hostAId: string, hostBId: string) => {
    if (!hostAId || !hostBId || hostAId === hostBId) return;
    const pKey = canonicalPairKey(hostAId, hostBId);
    const existing = ruleByPair.get(pKey);
    setEditingPair({ hostAId, hostBId });
    setPickedRelayId(existing?.relay_host_id || '');
    setSegAFamily(getRuleSegmentFamily(existing, hostAId));
    setSegBFamily(getRuleSegmentFamily(existing, hostBId));
    setErr('');
    setMoreMenuOpen(false);
    setDiag({ loading: false });
    if (existing && existing.relay_host_id) {
      setEvalInfo({
        host_a_id: hostAId,
        host_b_id: hostBId,
        relay_host_id: existing.relay_host_id,
        segment_a_effective_family: getRuleSegmentEffectiveFamily(existing, hostAId),
        segment_b_effective_family: getRuleSegmentEffectiveFamily(existing, hostBId),
        direct_ms: existing.direct_ms,
        relay_ms: existing.relay_ms,
      });
    } else {
      setEvalInfo(null);
    }
  };

  useEffect(() => {
    if (!editingPair || !pickedRelayId) {
      setEvalInfo(null);
      return;
    }
    const seq = ++evalSeqRef.current;
    const qs = new URLSearchParams({
      host_a_id: editingPair.hostAId,
      host_b_id: editingPair.hostBId,
      relay_host_id: pickedRelayId,
      segment_a_family: 'auto',
      segment_b_family: 'auto',
    });
    apiFetch<RelayRouteEvaluation>(`/api/v1/network/relay-routes/evaluate?${qs}`)
      .then((res) => {
        if (seq !== evalSeqRef.current) return;
        setEvalInfo(res || null);
      })
      .catch(() => {
        // 保持已有评估值，不干扰编辑
      });
  }, [editingPair?.hostAId, editingPair?.hostBId, pickedRelayId]);


  const editingKey = editingPair ? canonicalPairKey(editingPair.hostAId, editingPair.hostBId) : '';
  const editingRule = editingKey ? ruleByPair.get(editingKey) : undefined;
  const editingParentRule = editingKey && !editingRule ? subSegMap.get(editingKey) : undefined;
  const hostA = editingPair ? hostById.get(editingPair.hostAId) : undefined;
  const hostB = editingPair ? hostById.get(editingPair.hostBId) : undefined;
  const isEditingUnchanged = Boolean(
    editingRule &&
      editingPair &&
      pickedRelayId === editingRule.relay_host_id &&
      segAFamily === getRuleSegmentFamily(editingRule, editingPair.hostAId) &&
      segBFamily === getRuleSegmentFamily(editingRule, editingPair.hostBId)
  );

  const getRelayCandidateBlockReason = (candId: string): string => {
    if (!editingPair) return '';
    if (candId === editingPair.hostAId || candId === editingPair.hostBId) return '路径端点';
    const kAC = canonicalPairKey(editingPair.hostAId, candId);
    const kCB = canonicalPairKey(candId, editingPair.hostBId);
    if (ruleByPair.has(kAC) || ruleByPair.has(kCB)) {
      return '路径已中继';
    }
    return '';
  };

  const handleSaveRelay = async () => {
    if (!editingPair || !pickedRelayId) return;
    setSaving(true);
    setErr('');
    try {
      await apiFetch('/api/v1/network/relay-routes', {
        method: 'PUT',
        body: JSON.stringify({
          host_a_id: editingPair.hostAId,
          host_b_id: editingPair.hostBId,
          relay_host_id: pickedRelayId,
          segment_a_family: segAFamily,
          segment_b_family: segBFamily,
        }),
      });
      await onRulesChanged();
      const savedKey = canonicalPairKey(editingPair.hostAId, editingPair.hostBId);
      setMeasuredByPair((prev) => {
        if (!prev[savedKey]) return prev;
        const next = { ...prev };
        delete next[savedKey];
        return next;
      });
      setEditingPair(null);
      notify.success(editingRule ? '已更新中继配置' : '已保存中继规则并全局生效');
    } catch (e: any) {
      setErr(e.message || '保存中继规则失败');
    } finally {
      setSaving(false);
    }
  };

  const requestDeleteRelay = (
    hostAId: string,
    hostBId: string,
    label: string,
    closeModal = false
  ) => {
    setMoreMenuOpen(false);
    setRuleActionSheet(null);
    setPendingDelete({ hostAId, hostBId, label, closeModal });
  };

  const handleDeleteRelay = async (hostAId: string, hostBId: string, closeModal = false) => {
    setSaving(true);
    setErr('');
    try {
      const qs = new URLSearchParams({ host_a_id: hostAId, host_b_id: hostBId });
      await apiFetch(`/api/v1/network/relay-routes?${qs}`, { method: 'DELETE' });
      await onRulesChanged();
      const delKey = canonicalPairKey(hostAId, hostBId);
      setMeasuredByPair((prev) => {
        if (!prev[delKey]) return prev;
        const next = { ...prev };
        delete next[delKey];
        return next;
      });
      setMoreMenuOpen(false);
      setRuleActionSheet(null);
      if (closeModal) setEditingPair(null);
      notify.success('已取消中继并恢复直连');
    } catch (e: any) {
      setErr(e.message || '恢复直连失败');
      notify.error('恢复直连失败', e.message || undefined);
      throw e;
    } finally {
      setSaving(false);
    }
  };

  const runCompareDiag = async () => {
    if (!editingPair || !pickedRelayId) return;
    setDiag({ loading: true });
    try {
      const [directRes, relayRes] = await Promise.allSettled([
        apiFetch<any>('/api/v1/network/diagnose', {
          method: 'POST',
          body: JSON.stringify({
            source_host_id: editingPair.hostAId,
            target_host_id: editingPair.hostBId,
            protocol: 'tls',
            family: 'auto',
          }),
        }),
        apiFetch<any>('/api/v1/network/diagnose', {
          method: 'POST',
          body: JSON.stringify({
            source_host_id: editingPair.hostAId,
            target_host_id: editingPair.hostBId,
            relay_host_id: pickedRelayId,
            protocol: 'tls',
            family: 'auto',
            segment_a_family: segAFamily,
            segment_b_family: segBFamily,
          }),
        }),
      ]);
      const directVal =
        directRes.status === 'fulfilled'
          ? directRes.value
          : { error: directRes.reason?.message || '直连不可达' };
      const relayVal =
        relayRes.status === 'fulfilled'
          ? relayRes.value
          : { error: relayRes.reason?.message || '中继不可达' };
      setDiag({
        loading: false,
        direct: directVal,
        relay: relayVal,
      });
      const pKey = canonicalPairKey(editingPair.hostAId, editingPair.hostBId);
      const dMs =
        !directVal?.error && directVal?.loss_pct < 100 && directVal?.mean_ms > 0
          ? Number(directVal.mean_ms)
          : undefined;
      const rMs =
        !relayVal?.error && relayVal?.loss_pct < 100 && relayVal?.mean_ms > 0
          ? Number(relayVal.mean_ms)
          : undefined;
      if (dMs || rMs) {
        setMeasuredByPair((prev) => ({
          ...prev,
          [pKey]: {
            directMs: dMs ?? prev[pKey]?.directMs,
            relayMs:
              editingRule?.relay_host_id === pickedRelayId
                ? (rMs ?? prev[pKey]?.relayMs)
                : prev[pKey]?.relayMs,
          },
        }));
        if (editingRule) {
          onRulesChanged().catch(() => {});
        }
      }
    } catch (e: any) {
      setDiag({ loading: false, error: e.message || '实测失败' });
    }
  };

  const peerList = useMemo(
    () => mapHosts.filter((h) => h.id !== sourceHost?.id),
    [mapHosts, sourceHost?.id]
  );

  const modalOpen = Boolean(editingPair && hostA && hostB);

  return (
    <div className="space-y-4">
      {rulesStatus === 'error' && (
        <div className="px-3.5 py-2.5 rounded-[16px] bg-hm-negative/12 border border-hm-negative/28 text-hm-error text-xs flex flex-wrap items-center justify-between gap-2">
          <span>{rulesError || '加载全局中继规则失败，请重试。'}</span>
          <GlassButton
            size="sm"
            icon={<RefreshCw />}
            iconPosition="start"
            onClick={() => onRulesChanged()}
            className="!px-3 text-[11.5px] text-hm-error"
          >
            重试加载
          </GlassButton>
        </div>
      )}
      {err && !editingPair && (
        <div className="px-3.5 py-2.5 rounded-[16px] bg-hm-negative/12 border border-hm-negative/28 text-hm-error text-xs flex items-center justify-between gap-2">
          <span>{err}</span>
          <GlassButton
            size="sm"
            icon={<X />}
            onClick={() => setErr('')}
            className="w-8 !px-0"
            aria-label="关闭提示"
          />
        </div>
      )}

      {/* 交互式中继拓扑地图主卡 */}
      <div className="hm-card p-3.5 sm:p-4 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2.5 sm:gap-3">
          <div className="flex flex-wrap items-center gap-3 sm:gap-4 text-xs">
            <span className="font-semibold tracking-tight text-sm inline-flex items-center gap-1.5 text-[var(--hm-text)]">
              <Waypoints className="w-4 h-4 text-hm-warn shrink-0" />
              全局路径中继拓扑
            </span>
            <div className="flex flex-wrap items-center gap-3 text-[11px] text-[var(--hm-muted)]">
              <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                <span className="w-3.5 h-0.5 rounded-full bg-hm-accent inline-block" /> 直连
              </span>
              <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                <span className="w-3.5 h-1 rounded-full bg-hm-caution inline-block" /> 已中继
              </span>
              <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                <span className="w-2.5 h-2.5 rotate-45 bg-hm-caution inline-block" /> 中继节点
              </span>
            </div>
          </div>

          <SegmentedControl
            size="xs"
            fill={isMobile}
            value={focusRegion}
            onChange={setFocusRegion}
            options={[
              { value: 'GLOBAL', label: '全球' },
              { value: 'NA', label: '北美' },
              { value: 'EU', label: '欧洲' },
              { value: 'APAC', label: '亚太' },
            ]}
          />
        </div>

        <RelayTopologyMap
          sourceHost={sourceHost}
          hosts={mapHosts}
          rules={rules}
          directLatencyByHostId={directLatencyByHostId}
          measuredLatencyByPair={measuredByPair}
          focusRegion={focusRegion}
          selectedPairKey={editingKey}
          onSelectPath={openPathModal}
        />

        {/* 当前起点到各节点快选条（移动端单行横滑，PC 维持 wrap） */}
        {sourceHost && peerList.length > 0 && (
          <div className="pt-2.5 border-t border-[var(--hm-border)] flex flex-col sm:flex-row sm:flex-wrap sm:items-center gap-1.5 text-xs">
            <span className="text-[11px] text-[var(--hm-muted)] mr-1 whitespace-nowrap shrink-0">
              {sourceHost.name} 连线：
            </span>
            <div className="hm-scroll-x sm:overflow-visible flex sm:flex-wrap items-center gap-1.5 pb-0.5 sm:pb-0">
              {peerList.map((peer) => {
                const pKey = canonicalPairKey(sourceHost.id, peer.id);
                const rule = ruleByPair.get(pKey);
                const locked = !rule && subSegMap.has(pKey);
                return (
                  <button
                    key={peer.id}
                    type="button"
                    onClick={() => openPathModal(sourceHost.id, peer.id)}
                    className={`hm-pill-btn min-h-[34px] sm:min-h-0 px-3 py-1 text-[11px] ${
                      rule
                        ? '!bg-hm-caution/14 !border-hm-caution/38 !text-hm-warn font-semibold'
                        : locked
                          ? 'opacity-70'
                          : 'text-[var(--hm-text)]'
                    }`}
                  >
                    <span>{peer.name}</span>
                    {rule ? (
                      <span className="font-mono text-[10px] opacity-90">
                        经 {rule.relay_iata || rule.relay_name}
                      </span>
                    ) : locked ? (
                      <Lock className="w-2.5 h-2.5 opacity-75 shrink-0" />
                    ) : null}
                  </button>
                );
              })}
            </div>
          </div>
        )}
      </div>

      {/* 全系统已生效中继规则列表（PC 表格零回归；<768px 卡片化） */}
      <div className="hm-card overflow-hidden">
        <div className="px-4 py-3 border-b border-[var(--hm-border)] flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2 text-sm font-semibold tracking-tight text-[var(--hm-text)]">
            <Lock className="w-4 h-4 text-hm-warn shrink-0" />
            已生效全局中继路径
            <StatusPill tone="warn" className="font-mono">
              {rules.length}
            </StatusPill>
          </div>
          <span className="text-[11px] text-[var(--hm-muted)]">
            此路径上的传输将自动走中继
          </span>
        </div>

        {rules.length === 0 ? (
          <div className="p-8 text-center text-xs text-[var(--hm-muted)]">
            当前所有路径均为默认直连，点击上方地图中的任意连线即可设置中继节点
          </div>
        ) : (
          <>
            {/* 移动端 <768px 卡片列表 */}
            <div className="md:hidden divide-y divide-[var(--hm-border)]">
              {rules.map((r) => {
                const effA = formatFamilyShort(r.segment_a_effective_family);
                const effB = formatFamilyShort(r.segment_b_effective_family);
                const isAutoA = !r.segment_a_family || r.segment_a_family === 'auto';
                const isAutoB = !r.segment_b_family || r.segment_b_family === 'auto';
                return (
                  <div key={r.id} className="p-3.5 space-y-2.5 text-xs">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0 flex-1 space-y-1.5">
                        <div className="flex flex-wrap items-center gap-1.5 font-medium text-[var(--hm-text)]">
                          <span>{r.host_a_name || r.host_a_id}</span>
                          <ArrowRight className="w-3.5 h-3.5 text-hm-warn shrink-0" />
                          <StatusPill tone="warn" className="font-semibold">
                            <span
                              aria-hidden="true"
                              className={`size-1.5 rounded-full shrink-0 ${
                                r.relay_online
                                  ? 'bg-hm-positive'
                                  : 'bg-hm-negative'
                              }`}
                            />
                            {r.relay_name || r.relay_host_id}
                          </StatusPill>
                          <ArrowRight className="w-3.5 h-3.5 text-hm-warn shrink-0" />
                          <span>{r.host_b_name || r.host_b_id}</span>
                        </div>

                        <div className="flex flex-wrap items-center gap-1.5 text-[11px] font-mono">
                          <StatusPill tone="neutral" className="font-mono">
                            段1: {formatTransferFamily(r.segment_a_family)}
                            {isAutoA && effA ? ` (${effA})` : ''}
                          </StatusPill>
                          <StatusPill tone="neutral" className="font-mono">
                            段2: {formatTransferFamily(r.segment_b_family)}
                            {isAutoB && effB ? ` (${effB})` : ''}
                          </StatusPill>
                        </div>
                      </div>

                      <GlassButton
                        size="sm"
                        icon={<MoreHorizontal />}
                        onClick={() => setRuleActionSheet(r)}
                        className="w-8 !px-0"
                        aria-label="更多规则操作"
                      />
                    </div>
                  </div>
                );
              })}
            </div>

            {/* PC ≥768px 表格（套用 .hm-table，展示中继路径、两段协议与在线状态胶囊） */}
            <div className="hidden md:block overflow-x-auto">
              <table className="w-full text-left text-xs hm-table">
                <thead className="border-b border-[var(--hm-border)] text-[var(--hm-muted)]">
                  <tr>
                    <th className="py-2.5 px-4">路径（双向生效）</th>
                    <th className="py-2.5 px-3">两段链路协议</th>
                    <th className="py-2.5 px-3">状态</th>
                    <th className="py-2.5 px-4 text-right">操作</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--hm-border)]">
                  {rules.map((r) => {
                    const pairLabel = `${r.host_a_name || r.host_a_id} → ${
                      r.relay_name || r.relay_host_id
                    } → ${r.host_b_name || r.host_b_id}`;
                    return (
                      <tr key={r.id}>
                        <td className="py-2.5 px-4 font-medium">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span>{r.host_a_name || r.host_a_id}</span>
                            <ArrowRight className="w-3.5 h-3.5 text-hm-warn shrink-0" />
                            <StatusPill
                              tone="warn"
                              className="font-semibold"
                              title={r.relay_online ? '中继节点在线' : '中继节点离线'}
                            >
                              <span
                                aria-hidden="true"
                                className={`size-1.5 rounded-full shrink-0 ${
                                  r.relay_online
                                    ? 'bg-hm-positive'
                                    : 'bg-hm-negative'
                                }`}
                              />
                              <span>{r.relay_name || r.relay_host_id}</span>
                              {r.relay_iata && (
                                <span className="font-mono text-[10px] opacity-75">{r.relay_iata}</span>
                              )}
                            </StatusPill>
                            <ArrowRight className="w-3.5 h-3.5 text-hm-warn shrink-0" />
                            <span>{r.host_b_name || r.host_b_id}</span>
                          </div>
                        </td>
                        <td className="py-2.5 px-3 whitespace-nowrap">
                          {(() => {
                            const effA = formatFamilyShort(r.segment_a_effective_family);
                            const effB = formatFamilyShort(r.segment_b_effective_family);
                            const isAutoA = !r.segment_a_family || r.segment_a_family === 'auto';
                            const isAutoB = !r.segment_b_family || r.segment_b_family === 'auto';
                            return (
                              <div className="inline-flex items-center gap-1.5 font-mono text-[11px]">
                                <StatusPill
                                  tone="neutral"
                                  className="font-mono"
                                  title={`${r.host_a_name || r.host_a_id} ↔ ${r.relay_name || r.relay_host_id}`}
                                >
                                  <span>段1: {formatTransferFamily(r.segment_a_family)}</span>
                                  {isAutoA && effA && (
                                    <span className="text-hm-accent font-semibold">{effA}</span>
                                  )}
                                </StatusPill>
                                <span className="text-[var(--hm-muted)]">/</span>
                                <StatusPill
                                  tone="neutral"
                                  className="font-mono"
                                  title={`${r.relay_name || r.relay_host_id} ↔ ${r.host_b_name || r.host_b_id}`}
                                >
                                  <span>段2: {formatTransferFamily(r.segment_b_family)}</span>
                                  {isAutoB && effB && (
                                    <span className="text-hm-accent font-semibold">{effB}</span>
                                  )}
                                </StatusPill>
                              </div>
                            );
                          })()}
                        </td>
                        <td className="py-2.5 px-3">
                          <StatusPill tone="warn">
                            <Lock className="w-2.5 h-2.5 shrink-0" /> 已中继
                          </StatusPill>
                        </td>
                        <td className="py-2.5 px-4 text-right">
                          <GlassButtonGroup size="sm" material="clear" aria-label={`规则 ${pairLabel} 操作`}>
                            <GlassButtonGroupItem
                              onClick={() => {
                                onChangeSourceHostId(r.host_a_id);
                                openPathModal(r.host_a_id, r.host_b_id);
                              }}
                              className="!px-3 text-[11.5px]"
                            >
                              修改
                            </GlassButtonGroupItem>
                            <GlassButtonGroupSeparator />
                            <GlassButtonGroupItem
                              disabled={saving}
                              onClick={() => requestDeleteRelay(r.host_a_id, r.host_b_id, pairLabel)}
                              className="!px-3 text-[11.5px] text-hm-error"
                            >
                              <Trash2 />
                              恢复直连
                            </GlassButtonGroupItem>
                          </GlassButtonGroup>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </>
        )}
      </div>

      {/* 移动端规则卡片操作 Sheet */}
      <Sheet
        open={Boolean(ruleActionSheet)}
        onClose={() => setRuleActionSheet(null)}
        variant="auto"
        desktop="none"
        title="中继路径操作"
        subtitle={
          ruleActionSheet
            ? `${ruleActionSheet.host_a_name || ruleActionSheet.host_a_id} → ${
                ruleActionSheet.relay_name || ruleActionSheet.relay_host_id
              } → ${ruleActionSheet.host_b_name || ruleActionSheet.host_b_id}`
            : undefined
        }
      >
        {ruleActionSheet && (
          <div className="flex flex-col gap-2.5">
            <GlassButton
              size="lg"
              onClick={() => {
                const target = ruleActionSheet;
                setRuleActionSheet(null);
                onChangeSourceHostId(target.host_a_id);
                openPathModal(target.host_a_id, target.host_b_id);
              }}
              className="w-full"
            >
              修改中继配置
            </GlassButton>
            <GlassButton
              size="lg"
              material="tinted"
              disabled={saving}
              icon={<Trash2 />}
              iconPosition="start"
              onClick={() =>
                requestDeleteRelay(
                  ruleActionSheet.host_a_id,
                  ruleActionSheet.host_b_id,
                  `${ruleActionSheet.host_a_name || ruleActionSheet.host_a_id} → ${
                    ruleActionSheet.relay_name || ruleActionSheet.relay_host_id
                  } → ${ruleActionSheet.host_b_name || ruleActionSheet.host_b_id}`
                )
              }
              className="w-full bg-hm-danger text-white"
            >
              取消中继（恢复直连）
            </GlassButton>
          </div>
        )}
      </Sheet>

      {/* 路径中继设置弹窗 → 统一迁移到 <Sheet variant="full" desktop="dialog"> */}
      <Sheet
        open={modalOpen}
        onClose={() => setEditingPair(null)}
        variant="full"
        desktop="dialog"
        desktopMaxWidth="max-w-xl"
        title={
          <div className="flex items-center gap-2 min-w-0">
            <span className="w-7 h-7 rounded-[10px] bg-hm-caution/14 border border-hm-caution/30 flex items-center justify-center text-hm-warn shrink-0">
              <Waypoints className="w-4 h-4" />
            </span>
            <span className="font-semibold tracking-tight text-sm truncate">路径中继设置</span>
          </div>
        }
        headerActions={
          isCompactSheet && editingRule ? (
            <GlassButton
              size="sm"
              icon={<MoreHorizontal />}
              onClick={() => setMoreMenuOpen(true)}
              className="w-8 !px-0"
              aria-label="更多路径操作"
            />
          ) : undefined
        }
        footer={
          isCompactSheet ? (
            editingParentRule ? (
              <GlassButton
                size="lg"
                material="tinted"
                onClick={() => openPathModal(editingParentRule.host_a_id, editingParentRule.host_b_id)}
                className="w-full hm-primary"
              >
                转到该中继规则
              </GlassButton>
            ) : (
              <GlassButton
                size="lg"
                material="tinted"
                disabled={saving || !pickedRelayId || isEditingUnchanged}
                onClick={handleSaveRelay}
                className="w-full hm-primary"
              >
                {saving ? '保存中...' : editingRule ? '保存中继配置' : '保存中继并全局生效'}
              </GlassButton>
            )
          ) : (
            <div className="flex items-center justify-between gap-2 text-xs">
              <div>
                {editingRule && editingPair && (
                  <GlassButton
                    size="sm"
                    disabled={saving}
                    icon={<Trash2 />}
                    iconPosition="start"
                    onClick={() =>
                      requestDeleteRelay(
                        editingPair.hostAId,
                        editingPair.hostBId,
                        `${hostA?.name || editingPair.hostAId} → ${
                          editingRule.relay_name || editingRule.relay_host_id
                        } → ${hostB?.name || editingPair.hostBId}`,
                        true
                      )
                    }
                    className="!px-3 text-hm-error"
                  >
                    取消中继（恢复直连）
                  </GlassButton>
                )}
              </div>
              <div className="flex items-center gap-2">
                <GlassButton size="sm" onClick={() => setEditingPair(null)}>
                  取消
                </GlassButton>
                {!editingParentRule && (
                  <GlassButton
                    size="sm"
                    material="tinted"
                    disabled={saving || !pickedRelayId || isEditingUnchanged}
                    onClick={handleSaveRelay}
                    className="hm-primary"
                  >
                    {saving ? '保存中...' : editingRule ? '保存中继配置' : '保存中继并全局生效'}
                  </GlassButton>
                )}
              </div>
            </div>
          )
        }
      >
        {editingPair && hostA && hostB && (
          <div className="space-y-4 text-xs">
            {/* 路径拓扑预览 */}
            <div className="hm-card-subtle p-3.5 flex flex-wrap items-center justify-center gap-2">
              <span className="px-3 py-1 rounded-full bg-[var(--hm-surface)] border border-[var(--hm-border)] font-semibold text-[var(--hm-text)]">
                {hostA.name}
              </span>
              <ArrowRight
                className={`w-4 h-4 shrink-0 ${
                  pickedRelayId
                    ? 'text-hm-warn'
                    : 'text-hm-accent'
                }`}
              />
              {pickedRelayId ? (
                <>
                  <StatusPill tone="warn" className="!px-3 !py-1 !text-xs font-semibold">
                    <Radio className="w-3 h-3 shrink-0" />
                    {hostById.get(pickedRelayId)?.name || pickedRelayId}
                  </StatusPill>
                  <ArrowRight className="w-4 h-4 text-hm-warn shrink-0" />
                </>
              ) : (
                <StatusPill tone="info" className="font-medium">
                  直连
                </StatusPill>
              )}
              <span className="px-3 py-1 rounded-full bg-[var(--hm-surface)] border border-[var(--hm-border)] font-semibold text-[var(--hm-text)]">
                {hostB.name}
              </span>
            </div>

            {editingRule && (
              <div className="p-3 rounded-[14px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn flex items-center gap-2">
                <Lock className="w-4 h-4 shrink-0" />
                <span>
                  当前经 <b>{editingRule.relay_name || editingRule.relay_host_id}</b> 中继转发，可更换中继节点或恢复直连。
                </span>
              </div>
            )}

            {editingParentRule && (
              <div className="p-3.5 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error space-y-2.5">
                <div className="flex items-center gap-2 font-semibold">
                  <ShieldAlert className="w-4 h-4 shrink-0" />
                  该路径已被其他中继规则占用，不支持多级叠加
                </div>
                <div className="text-[11px] opacity-90">
                  所属规则：{editingParentRule.host_a_name || editingParentRule.host_a_id} →{' '}
                  {editingParentRule.relay_name || editingParentRule.relay_host_id} →{' '}
                  {editingParentRule.host_b_name || editingParentRule.host_b_id}
                </div>
                {!isCompactSheet && (
                  <GlassButton
                    size="sm"
                    onClick={() => openPathModal(editingParentRule.host_a_id, editingParentRule.host_b_id)}
                  >
                    转到该中继规则
                  </GlassButton>
                )}
              </div>
            )}

            {err && (
              <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error">
                {err}
              </div>
            )}

            {!editingParentRule && (
              <>
                {/* 选择中继节点 */}
                <div className="space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-1">
                    <span className="font-medium text-[var(--hm-text)]">选择中继节点（全局双向生效）</span>
                    <span className="text-[11px] text-[var(--hm-muted)]">
                      仅展示已开启入站中继的节点
                    </span>
                  </div>

                  {relayCapableHosts.length === 0 ? (
                    <div className="p-4 hm-card-subtle text-center text-[var(--hm-muted)]">
                      暂无可用的中继节点（请在节点配置中开启入站监听与中继功能）
                    </div>
                  ) : (
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 max-h-56 overflow-y-auto pr-0.5">
                      {relayCapableHosts.map((cand) => {
                        const blockReason = getRelayCandidateBlockReason(cand.id);
                        const disabled = Boolean(blockReason);
                        const selected = pickedRelayId === cand.id;
                        return (
                          <button
                            key={cand.id}
                            type="button"
                            disabled={disabled}
                            onClick={() => {
                              setPickedRelayId(cand.id);
                              setDiag({ loading: false });
                            }}
                            className={`text-left p-2.5 min-h-[48px] rounded-[14px] border transition flex items-center justify-between gap-2 disabled:opacity-40 disabled:cursor-not-allowed ${
                              selected
                                ? 'border-hm-caution bg-hm-caution/14 ring-1 ring-hm-caution/35'
                                : 'hm-card-subtle hover:border-hm-accent/45'
                            }`}
                          >
                            <div className="min-w-0">
                              <div className="flex items-center gap-1.5">
                                <span
                                  className={`size-2 rounded-full shrink-0 ${
                                    cand.online
                                      ? 'bg-hm-positive'
                                      : 'bg-[#8E8E93]'
                                  }`}
                                />
                                <span className="font-medium text-[var(--hm-text)] truncate">{cand.name}</span>
                              </div>
                              <div className="text-[10px] text-[var(--hm-muted)] font-mono mt-0.5 pl-3.5">
                                {cand.iata || 'Relay'}
                                {blockReason ? ` · ${blockReason}` : ''}
                              </div>
                            </div>
                            {selected && (
                              <CheckCircle2 className="w-4 h-4 text-hm-warn shrink-0" />
                            )}
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>

                {/* 分段链路协议策略 */}
                {pickedRelayId && (
                  <div className="hm-card-subtle p-3.5 space-y-2.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-medium text-[var(--hm-text)]">两段传输链路协议</span>
                      <span className="text-[11px] text-[var(--hm-muted)]">
                        Auto 按网络质量自动优选 IPv4/IPv6
                      </span>
                    </div>

                    <div className="space-y-2">
                      {(() => {
                        const effAShort = formatFamilyShort(evalInfo?.segment_a_effective_family);
                        const effBShort = formatFamilyShort(evalInfo?.segment_b_effective_family);
                        return (
                          <>
                            <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2 p-2.5 sm:px-3 sm:py-2 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
                              <div className="min-w-0 flex items-center gap-1.5 text-[11px]">
                                <StatusPill tone="info" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
                                  段 1
                                </StatusPill>
                                <span className="font-medium truncate">{hostA.name}</span>
                                <span className="text-[var(--hm-muted)] shrink-0">↔</span>
                                <span className="font-medium text-hm-warn truncate">
                                  {hostById.get(pickedRelayId)?.name || pickedRelayId}
                                </span>
                              </div>
                              <SegmentedControl
                                size="xs"
                                fill={isMobile}
                                value={segAFamily}
                                onChange={(v) => setSegAFamily(v as TransferIPFamilyOption)}
                                options={[
                                  { value: 'auto', label: effAShort ? `Auto (${effAShort})` : 'Auto' },
                                  { value: 'ipv4', label: 'IPv4' },
                                  { value: 'ipv6', label: 'IPv6' },
                                ]}
                              />
                            </div>

                            <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2 p-2.5 sm:px-3 sm:py-2 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
                              <div className="min-w-0 flex items-center gap-1.5 text-[11px]">
                                <StatusPill tone="info" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
                                  段 2
                                </StatusPill>
                                <span className="font-medium text-hm-warn truncate">
                                  {hostById.get(pickedRelayId)?.name || pickedRelayId}
                                </span>
                                <span className="text-[var(--hm-muted)] shrink-0">↔</span>
                                <span className="font-medium truncate">{hostB.name}</span>
                              </div>
                              <SegmentedControl
                                size="xs"
                                fill={isMobile}
                                value={segBFamily}
                                onChange={(v) => setSegBFamily(v as TransferIPFamilyOption)}
                                options={[
                                  { value: 'auto', label: effBShort ? `Auto (${effBShort})` : 'Auto' },
                                  { value: 'ipv4', label: 'IPv4' },
                                  { value: 'ipv6', label: 'IPv6' },
                                ]}
                              />
                            </div>
                          </>
                        );
                      })()}
                    </div>
                  </div>
                )}

                {/* 即时对比实测 */}
                {pickedRelayId && (
                  <div className="hm-card-subtle p-3.5 space-y-2.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-medium text-[var(--hm-text)] inline-flex items-center gap-1.5">
                        <Zap className="w-3.5 h-3.5 text-hm-warn shrink-0" /> 实时延迟对比
                      </span>
                      <GlassButton
                        size="sm"
                        disabled={diag.loading}
                        icon={<RefreshCw className={diag.loading ? 'animate-spin' : ''} />}
                        iconPosition="start"
                        onClick={runCompareDiag}
                        className="!px-3 text-[11.5px] text-hm-accent"
                      >
                        {diag.loading ? '实测中...' : '实测直连 vs 中继'}
                      </GlassButton>
                    </div>

                    {(diag.direct || diag.relay) && (
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 text-[11px] tabular-nums">
                        <div className="p-2.5 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)] space-y-1">
                          <div className="flex items-center justify-between gap-2 text-[var(--hm-muted)]">
                            <span>直连</span>
                            {!diag.direct?.error && formatFamilyShort(diag.direct?.family) && (
                              <span className="font-mono text-[10px] text-hm-accent">
                                {formatFamilyShort(diag.direct.family).toUpperCase()}
                              </span>
                            )}
                          </div>
                          {diag.direct?.error ? (
                            <div className="text-hm-error break-words leading-snug">
                              {diag.direct.error}
                            </div>
                          ) : (
                            <div
                              className="font-bold text-sm tabular-nums"
                              style={{
                                color: latencyColor(
                                  diag.direct.mean_ms,
                                  diag.direct.loss_pct,
                                  diag.direct.status_code
                                ),
                              }}
                            >
                              {fmtLatency(diag.direct.mean_ms, diag.direct.loss_pct, diag.direct.status_code)}
                            </div>
                          )}
                        </div>
                        <div className="p-2.5 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)] space-y-1">
                          <div className="flex items-center justify-between gap-2">
                            <span className="text-hm-warn font-medium">
                              经 {hostById.get(pickedRelayId)?.iata || '中继'} 中继
                            </span>
                            {!diag.relay?.error && diag.relay?.link_summary && (
                              <span className="font-mono text-[10px] text-[var(--hm-muted)]">
                                {diag.relay.link_summary}
                              </span>
                            )}
                          </div>
                          {diag.relay?.error ? (
                            <div className="text-hm-error break-words leading-snug">
                              {diag.relay.error}
                            </div>
                          ) : (
                            <div className="flex items-baseline justify-between gap-1">
                              <span
                                className="font-bold text-sm tabular-nums"
                                style={{
                                  color: latencyColor(
                                    diag.relay.mean_ms,
                                    diag.relay.loss_pct,
                                    diag.relay.status_code
                                  ),
                                }}
                              >
                                {fmtLatency(diag.relay.mean_ms, diag.relay.loss_pct, diag.relay.status_code)}
                              </span>
                              {diag.relay.relay_queue_ms >= 0 && (
                                <span className="text-[10px] text-[var(--hm-muted)] font-mono tabular-nums">
                                  排队 {fmtMs(diag.relay.relay_queue_ms)}
                                </span>
                              )}
                            </div>
                          )}
                        </div>
                      </div>
                    )}
                  </div>
                )}

                {/* 快速双向带宽测量评估 */}
                {(() => {
                  const rawA = hosts.find((h) => h.id === hostA.id);
                  const rawB = hosts.find((h) => h.id === hostB.id);
                  return (
                    <BandwidthTestCard
                      compact
                      sourceHostId={hostA.id}
                      sourceHostName={hostA.name}
                      sourceInboundEnabled={Boolean(rawA?.inbound?.enabled)}
                      targetHostId={hostB.id}
                      targetHostName={hostB.name}
                      targetInboundEnabled={Boolean(rawB?.inbound?.enabled)}
                      relayHostId={pickedRelayId || undefined}
                      relayHostName={pickedRelayId ? hostById.get(pickedRelayId)?.name : undefined}
                      relayIATA={pickedRelayId ? hostById.get(pickedRelayId)?.iata : undefined}
                      segmentAFamily={segAFamily}
                      segmentBFamily={segBFamily}
                    />
                  );
                })()}
              </>
            )}
          </div>
        )}
      </Sheet>

      {/* 移动端编辑弹窗内右上角「⋯」二级菜单：取消中继恢复直连 */}
      <Sheet
        open={moreMenuOpen}
        onClose={() => setMoreMenuOpen(false)}
        variant="auto"
        desktop="none"
        title="更多路径操作"
      >
        {editingPair && editingRule && (
          <GlassButton
            size="lg"
            material="tinted"
            disabled={saving}
            icon={<Trash2 />}
            iconPosition="start"
            onClick={() =>
              requestDeleteRelay(
                editingPair.hostAId,
                editingPair.hostBId,
                `${hostA?.name || editingPair.hostAId} → ${
                  editingRule.relay_name || editingRule.relay_host_id
                } → ${hostB?.name || editingPair.hostBId}`,
                true
              )
            }
            className="w-full bg-hm-danger text-white"
          >
            取消中继（恢复直连）
          </GlassButton>
        )}
      </Sheet>

      {/* Apple HIG Liquid Glass 删除/恢复直连确认弹窗 */}
      <ConfirmGlassDialog
        open={Boolean(pendingDelete)}
        onOpenChange={(o) => {
          if (!o) setPendingDelete(null);
        }}
        icon={<Trash2 className="size-5 text-hm-error" />}
        title="取消中继并恢复直连？"
        description={
          pendingDelete
            ? `移除全局中继规则「${pendingDelete.label}」后，此路径上的传输将立即恢复默认直连。`
            : undefined
        }
        confirmLabel="恢复直连"
        confirmVariant="solid"
        onConfirm={async () => {
          if (!pendingDelete) return;
          const { hostAId, hostBId, closeModal } = pendingDelete;
          await handleDeleteRelay(hostAId, hostBId, closeModal);
          setPendingDelete(null);
        }}
      />
    </div>
  );
};
