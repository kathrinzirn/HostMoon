import React from 'react';
import { PortalPublishStatus } from './PortalPublishStatus';
import type { PublicPortalEditor } from './usePublicPortalSettings';
import { Eye } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { Checkbox, Switch } from '../../components/ui/GlassControls';
// hm:if network
import { Globe, Grid3X3 } from 'lucide-react';
import { StatusPill } from '../../components/ui/GlassSurface';
import { portalLabels } from './publicPortalDraft';
// hm:end
import { SelectDropdown } from '../../components/SelectDropdown';

export interface PublicPortalSettingsTabProps {
  isMobile: boolean;
  hosts: any[];
  portal: PublicPortalEditor;
  hostPubLock: Record<string, boolean>;
  hostPubOptimistic: Record<string, Record<string, boolean>>;
  hostPubSyncEpoch: Record<string, number>;
  hostAliasDraft: Record<string, string>;
  setHostAliasDraft: React.Dispatch<React.SetStateAction<Record<string, string>>>;
  onPreviewPublic: () => void;
  updateHostPublicPatch: (h: any, patchPub: Record<string, any>) => Promise<void> | void;
}

export const PublicPortalSettingsTab: React.FC<PublicPortalSettingsTabProps> = ({
  isMobile,
  hosts,
  portal,
  hostPubLock,
  hostPubOptimistic,
  hostPubSyncEpoch,
  hostAliasDraft,
  setHostAliasDraft,
  onPreviewPublic,
  updateHostPublicPatch,
}) => {
  if (!portal.state) return null;
  const pubCfg = portal.state.draft;
  // hm:if network
  const probeHosts = hosts.filter((h) => h.modules?.net_probe);
  const allProbeIDs = probeHosts.map((h) => h.id);
  const visibleProbeIDs = probeHosts.filter((h) => hostPubOptimistic[h.id]?.visible ?? h.public?.visible).map((h) => h.id);
  const chinaIDs: string[] = pubCfg.public_china_source_host_ids || [];
  const globalIDs: string[] = pubCfg.public_global_source_host_ids || [];
  const scopeCards: Array<{
    scope: 'china' | 'global';
    title: string;
    desc: string;
    icon: React.ReactNode;
    ids: string[];
    otherIDs: string[];
    otherLabel: string;
    accentActive: string;
  }> = [
    {
      scope: 'china',
      title: '中国四网 · 可展示节点',
      desc: '选择游客在「中国四网」中可见的观测节点。全部清空后隐藏该页签及四网延迟和路由数据。',
      icon: <Grid3X3 className="w-3.5 h-3.5 text-hm-accent shrink-0" />,
      ids: chinaIDs,
      otherIDs: globalIDs,
      otherLabel: '同步全球',
      accentActive: 'hm-pill-btn-active font-medium',
    },
    {
      scope: 'global',
      title: '全球网络 · 可展示节点',
      desc: '选择游客在「全球网络」中可见的观测节点。全部清空后仅展示公开主机基础指标。',
      icon: <Globe className="w-3.5 h-3.5 text-hm-violet shrink-0" />,
      ids: globalIDs,
      otherIDs: chinaIDs,
      otherLabel: '同步四网',
      accentActive: '!border-hm-violet/55 !bg-hm-violet/14 !text-hm-violet font-medium',
    },
  ];
  // hm:end
  const visibleHosts = hosts.filter((h) => h.profile !== 'ops-lite');

  return (
    <div className="space-y-4 text-xs">
      <div className="hm-card p-4 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="font-semibold text-sm text-[var(--hm-text)]">游客面板配置</h3>
          <GlassButton
            size="sm"
            material="clear"
            icon={<Eye />}
            iconPosition="start"
            onClick={onPreviewPublic}
          >
            预览已发布的游客视图
          </GlassButton>
        </div>

        <div className="grid grid-cols-1 md:grid-cols-4 gap-3">
          <div>
            <label className="block text-[var(--hm-muted)] mb-1">页面标题</label>
            <input value={pubCfg.site_title || ''} onChange={(e) => portal.edit({ site_title: e.target.value })} className="hm-input w-full h-10 px-3" />
          </div>
          <div>
            <label className="block text-[var(--hm-muted)] mb-1">副标题</label>
            <input value={pubCfg.subtitle || ''} onChange={(e) => portal.edit({ subtitle: e.target.value })} className="hm-input w-full h-10 px-3" />
          </div>
          <div>
            <label className="block text-[var(--hm-muted)] mb-1">顶部公告（可选）</label>
            <input value={pubCfg.announcement || ''} onChange={(e) => portal.edit({ announcement: e.target.value })} placeholder="如：系统运行正常" className="hm-input w-full h-10 px-3" />
          </div>
          <div>
            <label className="block text-[var(--hm-muted)] mb-1">默认主题</label>
            <SelectDropdown
              size="md"
              className="w-full"
              value={pubCfg.default_theme || 'dark'}
              onChange={(v) => portal.edit({ default_theme: v })}
              options={[
                { value: 'dark', label: '深色 Dark' },
                { value: 'light', label: '浅色 Light' },
              ]}
            />
          </div>
        </div>

        <div className="flex flex-wrap gap-x-5 gap-y-2.5 pt-1">
          {([
            { key: 'enabled', label: '启用游客展示面板' },
            { key: 'show_nodes_tab', label: '公开节点主机指标（CPU/内存/流量）' },
            // hm:if network
            { key: 'show_network_tab', label: '展示全球网络与四网监控' },
            { key: 'show_network_alerts', label: '展示网络状态告警' },
            // hm:end
            // hm:if network
            { key: 'show_compare_in_public', label: '四网允许多线趋势对比' },
            { key: 'show_mesh_in_public', label: '展示全球网络节点互测链路' },
            // hm:end
          ] as const).map((sw) => (
            <div key={sw.key} className="flex items-center gap-2 text-[var(--hm-text)] select-none">
              <Switch
                size="sm"
                label=""
                aria-label={sw.label}
                checked={!!pubCfg[sw.key]}
                onChange={(checked) => portal.edit({ [sw.key]: checked })}
              />
              <span
                className="cursor-pointer"
                onClick={() => portal.edit({ [sw.key]: !pubCfg[sw.key] })}
              >
                {sw.label}
              </span>
            </div>
          ))}
        </div>

        {/* hm:if network */}
        <div className="hm-card-subtle p-3.5 space-y-2">
          <div className="flex flex-wrap items-center gap-x-5 gap-y-2.5">
            {(['show_china_traces', 'show_global_traces'] as const).map((key) => (
              <Switch key={key} size="sm" label={portalLabels[key]} checked={pubCfg[key]}
                onChange={(checked) => portal.edit({ [key]: checked })} />
            ))}
          </div>
          <p className="text-[11px] leading-relaxed text-[var(--hm-muted)]">
            默认关闭。只读展示已公开线路的逐跳记录。全球网络还需开启节点互测展示并选定追踪目标。服务端仅返回掩码后的公网 IP，隐藏私网地址和主机名。
          </p>
        </div>
        {/* hm:end */}
        <p className="text-[var(--hm-muted)]">面板选项和批量修改需发布后生效。逐台勾选会即时保存该节点，其余草稿保留。</p>
        {/* hm:if network */}
        {/* W-27: 中国四网与全球网络节点可展示性独立白名单 */}
        {pubCfg.show_network_tab && hosts.length > 0 && (
          <div className="grid grid-cols-1 xl:grid-cols-2 gap-3 pt-1">
            {scopeCards.map((card) => (
              <div key={card.scope} className="hm-card-subtle p-3.5 space-y-2.5 min-w-0">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5 font-semibold text-xs text-[var(--hm-text)]">
                    {card.icon}
                    <span>{card.title}</span>
                    <StatusPill tone="neutral" className="font-mono text-[10px] px-1.5 py-0">
                      {card.ids.filter((id) => allProbeIDs.includes(id)).length} / {probeHosts.length}
                    </StatusPill>
                  </div>
                  <div className="flex flex-wrap items-center gap-1 text-[10.5px]">
                    <button
                      type="button"
                      onClick={() => portal.updateScope(card.scope, visibleProbeIDs)}
                      className="hm-pill-btn !px-2.5 !py-1 text-[10.5px]"
                      title="仅勾选已开启「公开展示」的节点"
                    >
                      仅已公开
                    </button>
                    <button
                      type="button"
                      onClick={() => portal.updateScope(card.scope, allProbeIDs)}
                      className="hm-pill-btn !px-2.5 !py-1 text-[10.5px]"
                    >
                      全选
                    </button>
                    <button
                      type="button"
                      onClick={() => portal.updateScope(card.scope, card.otherIDs)}
                      className="hm-pill-btn !px-2.5 !py-1 text-[10.5px]"
                    >
                      {card.otherLabel}
                    </button>
                    <button
                      type="button"
                      onClick={() => portal.updateScope(card.scope, [])}
                      className="hm-pill-btn !px-2.5 !py-1 text-[10.5px] hover:!text-hm-error hover:!border-hm-negative/40"
                    >
                      清空
                    </button>
                  </div>
                </div>
                <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed">{card.desc}</p>
                <div className="flex flex-wrap gap-2">
                  {probeHosts.map((h) => {
                    const active = card.ids.includes(h.id);
                    return (
                      <button
                        type="button"
                        key={h.id}
                        aria-pressed={active}
                        onClick={() => portal.toggleDraft(card.scope, h.id)}
                        className={`hm-pill-btn px-3 py-1.5 text-[11.5px] leading-none ${active ? card.accentActive : ''}`}
                      >
                        <span>{h.public?.public_alias || h.name}</span>
                        {h.iata && <span className="text-[9.5px] font-mono opacity-70">{h.iata}</span>}
                        {!h.public?.visible && (
                          <span className="text-[9px] px-1 rounded bg-black/[0.06] dark:bg-white/[0.1] text-[var(--hm-muted)]">未公开卡</span>
                        )}
                      </button>
                    );
                  })}
                </div>
                {card.scope === 'global' && pubCfg.show_mesh_in_public && (
                  <div className="flex items-center gap-2.5 pt-2 border-t border-[var(--hm-border)] text-[11px] text-[var(--hm-text)] select-none">
                    <Switch
                      size="sm"
                      label=""
                      aria-label="严格限定互测对端"
                      checked={!!pubCfg.global_mesh_only_selected}
                      onChange={(checked) => portal.edit({ global_mesh_only_selected: checked })}
                    />
                    <span
                      className="cursor-pointer"
                      onClick={() => portal.edit({ global_mesh_only_selected: !pubCfg.global_mesh_only_selected })}
                    >
                      严格限定互测对端，仅展示上方已勾选节点之间的互测链路
                    </span>
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
        {/* hm:end */}

        <PortalPublishStatus portal={portal} hosts={hosts} />
      </div>

      {/* 逐台主机白名单字段勾选（W-08 PATCH + 公开别名）：按断点仅挂载当前视图分支 */}
      <div className="hm-card overflow-hidden">
        <div className="p-3.5 border-b border-[var(--hm-border)] font-semibold text-sm text-[var(--hm-text)]">
          按节点配置公开项与别名（轻量运维节点默认隐藏）
        </div>

        {isMobile ? (
          <div className="divide-y divide-[var(--hm-border)]">
            {visibleHosts.map((h) => {
              const locked = !!hostPubLock[h.id];
              const aliasVal = hostAliasDraft[h.id] ?? (h.public?.public_alias || '');
              const dirtyAlias = aliasVal !== (h.public?.public_alias || '');
              const hostOpt = hostPubOptimistic[h.id] || {};
              return (
                <div key={h.id} className={`p-3.5 space-y-2.5 ${locked ? 'opacity-60' : ''}`}>
                  <div className="font-semibold text-sm text-[var(--hm-text)]">{h.name}</div>
                  <div className="flex items-center gap-2">
                    <input
                      value={aliasVal}
                      onChange={(e) => setHostAliasDraft({ ...hostAliasDraft, [h.id]: e.target.value })}
                      placeholder="游客脱敏别名（留空自动生成）"
                      className="hm-input flex-1 min-w-0 h-10 px-3 text-xs"
                    />
                    {dirtyAlias && (
                      <button
                        type="button"
                        disabled={locked}
                        onClick={() => void updateHostPublicPatch(h, { public_alias: aliasVal.trim() })}
                        className="hm-pill-btn hm-pill-btn-active h-10 px-3.5 font-semibold text-xs shrink-0"
                      >
                        保存
                      </button>
                    )}
                  </div>
                  <div className="grid grid-cols-2 gap-2">
                    {([
                      { key: 'visible', label: '公开展示' },
                      { key: 'show_system', label: '健康分/CPU/内存' },
                      { key: 'show_bandwidth', label: '实时带宽' },
                      { key: 'show_billing', label: '账单进度' },
                    ] as const).map((item) => {
                      const checked = item.key in hostOpt ? Boolean(hostOpt[item.key]) : !!h.public?.[item.key];
                      return (
                        <div
                          key={item.key}
                          className="min-h-10 px-2.5 rounded-xl bg-[var(--hm-surface-2)] border border-[var(--hm-border)] flex items-center gap-2 text-xs text-[var(--hm-text)] select-none"
                        >
                          <Checkbox
                            size="sm"
                            label=""
                            aria-label={`节点 ${h.name} ${item.label}`}
                            syncEpoch={hostPubSyncEpoch[`${h.id}:${item.key}`] || 0}
                            disabled={locked}
                            checked={checked}
                            onChange={(nextChecked) => void updateHostPublicPatch(h, { [item.key]: nextChecked })}
                          />
                          <span
                            className={`truncate flex-1 ${locked ? 'cursor-not-allowed' : 'cursor-pointer'}`}
                            onClick={() => {
                              if (!locked) void updateHostPublicPatch(h, { [item.key]: !checked });
                            }}
                          >
                            {item.label}
                          </span>
                        </div>
                      );
                    })}
                    {/* hm:if network */}
                    {h.modules?.net_probe && (['china', 'global'] as const).map((scope) => {
                      const list: string[] = scope === 'china'
                        ? (pubCfg.public_china_source_host_ids || [])
                        : (pubCfg.public_global_source_host_ids || []);
                      const scopeLabel = scope === 'china' ? '中国四网' : '全球网络';
                      const scopeLocked = locked || portal.locked(scope, h.id);
                      return (
                        <div
                          key={scope}
                          className="min-h-10 px-2.5 rounded-xl bg-[var(--hm-surface-2)] border border-[var(--hm-border)] flex items-center gap-2 text-xs text-[var(--hm-text)] select-none"
                        >
                          <Checkbox
                            size="sm"
                            label=""
                            aria-label={`节点 ${h.name} ${scopeLabel}`}
                            disabled={scopeLocked}
                            checked={list.includes(h.id)}
                            onChange={() => void portal.toggleInstant(scope, h.id)}
                          />
                          <span
                            className={`truncate flex-1 ${scopeLocked ? 'cursor-not-allowed' : 'cursor-pointer'}`}
                            onClick={() => {
                              if (!scopeLocked) void portal.toggleInstant(scope, h.id);
                            }}
                          >
                            {scopeLabel}
                          </span>
                        </div>
                      );
                    })}
                    {/* hm:end */}
                  </div>
                </div>
              );
            })}
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="hm-table w-full text-left">
              <thead className="border-b border-[var(--hm-border)] text-[var(--hm-muted)]">
                <tr>
                  <th className="py-2.5 px-4">节点名称</th>
                  <th className="py-2.5 px-3">游客公开别名</th>
                  <th className="py-2.5 px-3 text-center">公开展示</th>
                  <th className="py-2.5 px-3 text-center">健康分/CPU/内存</th>
                  <th className="py-2.5 px-3 text-center">实时带宽</th>
                  <th className="py-2.5 px-3 text-center">账单进度</th>
                  {/* hm:if network */}
                  <th className="py-2.5 px-3 text-center">中国四网</th>
                  <th className="py-2.5 px-3 text-center">全球网络</th>
                  {/* hm:end */}
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--hm-border)]">
                {visibleHosts.map((h) => {
                  const locked = !!hostPubLock[h.id];
                  const aliasVal = hostAliasDraft[h.id] ?? (h.public?.public_alias || '');
                  const hostOpt = hostPubOptimistic[h.id] || {};
                  return (
                    <tr key={h.id} className={locked ? 'opacity-60' : ''}>
                      <td className="py-2.5 px-4 font-medium text-[var(--hm-text)]">{h.name}</td>
                      <td className="py-2 px-3">
                        <div className="flex items-center gap-1.5">
                          <input
                            value={aliasVal}
                            onChange={(e) => setHostAliasDraft({ ...hostAliasDraft, [h.id]: e.target.value })}
                            placeholder="脱敏别名"
                            className="hm-input w-36 px-2.5 py-1 text-[11px]"
                          />
                          {aliasVal !== (h.public?.public_alias || '') && (
                            <button
                              type="button"
                              disabled={locked}
                              onClick={() => void updateHostPublicPatch(h, { public_alias: aliasVal.trim() })}
                              className="hm-pill-btn hm-pill-btn-active !px-2.5 !py-1 text-[10px]"
                            >
                              保存
                            </button>
                          )}
                        </div>
                      </td>
                      {([
                        { key: 'visible', label: '公开展示' },
                        { key: 'show_system', label: '健康分/CPU/内存' },
                        { key: 'show_bandwidth', label: '实时带宽' },
                        { key: 'show_billing', label: '账单进度' },
                      ] as const).map((item) => {
                        const checked = item.key in hostOpt ? Boolean(hostOpt[item.key]) : !!h.public?.[item.key];
                        return (
                          <td key={item.key} className="py-2.5 px-3 text-center">
                            <span className="inline-flex items-center justify-center align-middle">
                              <Checkbox
                                size="sm"
                                label=""
                                aria-label={`节点 ${h.name} ${item.label}`}
                                syncEpoch={hostPubSyncEpoch[`${h.id}:${item.key}`] || 0}
                                disabled={locked}
                                checked={checked}
                                onChange={(nextChecked) => void updateHostPublicPatch(h, { [item.key]: nextChecked })}
                              />
                            </span>
                          </td>
                        );
                      })}
                      {/* hm:if network */}
                      {(['china', 'global'] as const).map((scope) => {
                        const canProbe = !!h.modules?.net_probe;
                        const list: string[] = scope === 'china'
                          ? (pubCfg.public_china_source_host_ids || [])
                          : (pubCfg.public_global_source_host_ids || []);
                        const scopeLabel = scope === 'china' ? '中国四网' : '全球网络';
                        return (
                          <td key={scope} className="py-2.5 px-3 text-center">
                            {canProbe ? (
                              <span
                                className="inline-flex items-center justify-center align-middle"
                                title={scope === 'china' ? '即时切换该节点在游客「中国四网」的可展示性' : '即时切换该节点在游客「全球网络」的可展示性'}
                              >
                                <Checkbox
                                  size="sm"
                                  label=""
                                  aria-label={`节点 ${h.name} ${scopeLabel}`}
                                  disabled={locked || portal.locked(scope, h.id)}
                                  checked={list.includes(h.id)}
                                  onChange={() => void portal.toggleInstant(scope, h.id)}
                                />
                              </span>
                            ) : (
                              <span className="text-[11px] text-[var(--hm-muted)] opacity-50">—</span>
                            )}
                          </td>
                        );
                      })}
                      {/* hm:end */}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  );
};

export default PublicPortalSettingsTab;
