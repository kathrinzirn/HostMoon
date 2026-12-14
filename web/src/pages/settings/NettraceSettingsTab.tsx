import React from 'react';
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Compass,
  ExternalLink,
  Eye,
  EyeOff,
  RefreshCw,
  Route,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Trash2,
} from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { Switch } from '../../components/ui/GlassControls';
import { StatusPill } from '../../components/ui/GlassSurface';
import { SelectDropdown } from '../../components/SelectDropdown';
import { SegmentedControl } from '../../components/SegmentedControl';
import { GlobalTraceSettings } from '../../components/network/GlobalTraceSettings';
import { fmtTime, zhCollator } from '../../api';
import { pickDefaultSource } from '../../utils/continents';
import { routeBadgeClass } from '../../utils/networkColors';

export type AnomalySensitivityLevel = 'high' | 'medium' | 'low';

export interface AnomalySensitivityMetaItem {
  label: string;
  pill: string;
  tone: 'warn' | 'ok' | 'info';
  desc: string;
  metrics: string;
}

export interface TraceV4TestResult {
  ok: boolean;
  status_code?: number;
  latency_ms?: number;
  remaining?: string;
  expires_at?: string;
  quota_source?: string;
  sample_location?: string;
  message?: string;
}

export interface TraceNodeStatusItem {
  host_id: string;
  host_name: string;
  os?: string;
  arch?: string;
  online: boolean;
  installed: boolean;
  path?: string;
  version?: string;
  supports_v4: boolean;
  error?: string;
}

export interface NettraceSettingsTabProps {
  isMobile: boolean;
  hosts: any[];
  anomalySensitivityMeta: Record<AnomalySensitivityLevel, AnomalySensitivityMetaItem>;
  section: 'global' | 'china';
  chinaISPICMPEnabled: boolean;
  chinaISPICMPBusy: boolean;
  chinaISPICMPSyncEpoch: number;
  chinaISPICMPUpdatedAt: string;
  toggleChinaISPICMP: (next: boolean) => Promise<void> | void;
  anomalyPremiumOnly: boolean;
  anomalyPremiumBusy: boolean;
  anomalyPremiumSyncEpoch: number;
  toggleAnomalyPremiumOnly: (next: boolean) => Promise<void> | void;
  defaultSourceHostId: string;
  defaultSourceBusy: boolean;
  updateDefaultSourceHostId: (nextId: string) => Promise<void> | void;
  anomalySensitivity: AnomalySensitivityLevel;
  anomalySensitivityBusy: boolean;
  updateAnomalySensitivity: (next: AnomalySensitivityLevel) => Promise<void> | void;
  traceCfg: any;
  setTraceCfg: React.Dispatch<React.SetStateAction<any>>;
  traceFreqPreset: string;
  setTraceFreqPreset: (value: string) => void;
  traceBusy: boolean;
  traceV4TokenDraft: string;
  setTraceV4TokenDraft: (value: string) => void;
  showTraceV4Token: boolean;
  setShowTraceV4Token: React.Dispatch<React.SetStateAction<boolean>>;
  traceV4Testing: boolean;
  traceV4TestRes: TraceV4TestResult | null;
  testTraceV4Token: () => Promise<void> | void;
  clearTraceV4Token: () => void;
  saveTraceCfg: () => Promise<void> | void;
  traceNodeStatuses: TraceNodeStatusItem[];
  traceNodesLoading: boolean;
  traceNodesCheckedOnce: boolean;
  loadTraceNodeStatuses: () => Promise<void> | void;
}

const ROUTE_BADGE_RULES = [
  { badge: 'CTG-GIA', tier: 'premium', desc: 'CTGNet + 59.43 / AS4809' },
  { badge: 'CUP-9929', tier: 'premium', desc: 'AS9929 / CNC-BackBone / CUII' },
  { badge: 'CMIN2', tier: 'premium', desc: 'AS58807' },
  { badge: 'CN2 GIA', tier: 'premium', desc: 'AS4809 / 59.43' },
  { badge: 'CTG-163 / *', tier: 'direct', desc: 'AS23764 → 163 / 其他骨干' },
  { badge: 'CUG-4837', tier: 'direct', desc: 'AS10099 → AS4837' },
  { badge: 'CMI / 163 / 4837', tier: 'direct', desc: 'AS58453 / AS4134 / AS4837' },
  { badge: 'Tier-1', tier: 'transit', desc: 'TATA-4837 / NTT-163 等' },
] as const;

function renderNodeTraceStatusPill(ns: TraceNodeStatusItem, compact = false) {
  const cls = compact ? 'text-[10px]' : undefined;
  if (!ns.online) return <StatusPill tone="neutral" className={cls}>离线</StatusPill>;
  if (ns.installed) return <StatusPill tone="ok" className={cls}>内置就绪</StatusPill>;
  if ((ns.error || '').includes('net_probe') || (ns.error || '').includes('禁用')) {
    return <StatusPill tone="neutral" className={cls}>未启用探测</StatusPill>;
  }
  if ((ns.error || '').includes('升级')) {
    return <StatusPill tone="warn" className={cls}>需升级 Agent</StatusPill>;
  }
  return <StatusPill tone="neutral" className={cls}>不支持</StatusPill>;
}

export const NettraceSettingsTab: React.FC<NettraceSettingsTabProps> = ({
  isMobile,
  hosts,
  anomalySensitivityMeta,
  section,
  chinaISPICMPEnabled,
  chinaISPICMPBusy,
  chinaISPICMPSyncEpoch,
  chinaISPICMPUpdatedAt,
  toggleChinaISPICMP,
  anomalyPremiumOnly,
  anomalyPremiumBusy,
  anomalyPremiumSyncEpoch,
  toggleAnomalyPremiumOnly,
  defaultSourceHostId,
  defaultSourceBusy,
  updateDefaultSourceHostId,
  anomalySensitivity,
  anomalySensitivityBusy,
  updateAnomalySensitivity,
  traceCfg,
  setTraceCfg,
  traceFreqPreset,
  setTraceFreqPreset,
  traceBusy,
  traceV4TokenDraft,
  setTraceV4TokenDraft,
  showTraceV4Token,
  setShowTraceV4Token,
  traceV4Testing,
  traceV4TestRes,
  testTraceV4Token,
  clearTraceV4Token,
  saveTraceCfg,
  traceNodeStatuses,
  traceNodesLoading,
  traceNodesCheckedOnce,
  loadTraceNodeStatuses,
}) => {
  const showUpdatedAt =
    Boolean(chinaISPICMPUpdatedAt) &&
    !String(chinaISPICMPUpdatedAt).startsWith('0001-') &&
    new Date(chinaISPICMPUpdatedAt).getUTCFullYear() > 1970;

  const probeHosts = hosts
    .filter((h) => h.modules?.net_probe && h.status !== 'retired')
    .slice()
    .sort((a, b) => {
      const aPek = String(a.iata || '').toUpperCase() === 'PEK' && a.region !== 'HOME' ? 0 : 1;
      const bPek = String(b.iata || '').toUpperCase() === 'PEK' && b.region !== 'HOME' ? 0 : 1;
      if (aPek !== bPek) return aPek - bPek;
      const aHome = a.region === 'HOME' ? 1 : 0;
      const bHome = b.region === 'HOME' ? 1 : 0;
      if (aHome !== bHome) return aHome - bHome;
      return zhCollator.compare(String(a.name || ''), String(b.name || ''));
    });
  const autoResolved = pickDefaultSource(
    probeHosts.map((h) => ({ id: h.id, iata: h.iata, region: h.region, online: h.online !== false })),
    ''
  );
  const autoHost = autoResolved ? probeHosts.find((h) => h.id === autoResolved.id) : null;
  const selectedHost = defaultSourceHostId ? probeHosts.find((h) => h.id === defaultSourceHostId) : null;
  const pillLabel = defaultSourceBusy
    ? '保存中…'
    : selectedHost
      ? `${selectedHost.iata ? `${String(selectedHost.iata).toUpperCase()} · ` : ''}${selectedHost.name}`
      : autoHost
        ? `自动 · 优先 PEK（${String(autoHost.iata || '自动').toUpperCase()}）`
        : '自动 · 优先 PEK';

  const readyCount = traceNodeStatuses.filter((x) => x.online && x.installed).length;
  const upgradeCount = traceNodeStatuses.filter((x) => x.online && !x.installed).length;
  const sensitivityInfo = anomalySensitivityMeta[anomalySensitivity];

  if (section === 'global') {
    return (
      <div className="space-y-4 text-xs">
        <GlobalTraceSettings initialSourceId={selectedHost?.id || autoHost?.id} />

        {/* 平台默认观测源（管理端与游客端全球网络共享；留空时默认自动优先 PEK） */}
        <div className="hm-card p-5 flex flex-col lg:flex-row lg:items-center justify-between gap-4">
          <div className="space-y-1.5 min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <Compass className="w-4 h-4 text-hm-accent shrink-0" />
              <h3 className="font-semibold text-sm tracking-tight text-[var(--hm-text)]">默认观测源</h3>
              <StatusPill tone={selectedHost ? 'info' : 'neutral'} className="!text-[10.5px] max-w-[260px] truncate">
                {pillLabel}
              </StatusPill>
            </div>
            <p className="text-[11.5px] text-[var(--hm-muted)] leading-relaxed">
              管理端和游客端首次打开全球网络时使用此节点。自动选择时优先北京（PEK）。游客只能使用对外公开的观测节点。
            </p>
          </div>
          <div
            className={`shrink-0 self-start lg:self-center w-full lg:w-[300px] transition-opacity ${
              chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy || defaultSourceBusy
                ? 'pointer-events-none opacity-60'
                : ''
            }`}
            aria-busy={defaultSourceBusy}
          >
            <SelectDropdown
              size="md"
              className="w-full"
              value={defaultSourceHostId}
              onChange={(v) => void updateDefaultSourceHostId(v)}
              aria-label="选择默认观测源"
              options={[
                {
                  value: '',
                  label: autoHost
                    ? `自动 · 优先 PEK（当前：${autoHost.name}）`
                    : '自动 · 优先 PEK',
                },
                ...probeHosts.map((h) => ({
                  value: h.id,
                  label: `${h.iata ? `[${String(h.iata).toUpperCase()}] ` : ''}${h.name}${h.region === 'HOME' ? ' · 内网' : ''}`,
                })),
              ]}
            />
          </div>
        </div>

        {/* 网络降级研判灵敏度（3 档可调：高灵敏 / 中档[默认] / 低灵敏） */}
        <div className="hm-card p-5 flex flex-col lg:flex-row lg:items-center justify-between gap-4">
          <div className="space-y-1.5 min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <SlidersHorizontal className="w-4 h-4 text-hm-accent shrink-0" />
              <h3 className="font-semibold text-sm text-[var(--hm-text)]">网络降级研判灵敏度</h3>
              <StatusPill tone={sensitivityInfo.tone} className="!text-[10.5px]">
                {anomalySensitivityBusy ? '同步中…' : sensitivityInfo.pill}
              </StatusPill>
            </div>
            <p className="text-[11.5px] text-[var(--hm-muted)] leading-relaxed">
              {sensitivityInfo.desc}
            </p>
            <div className="text-[10.5px] text-[var(--hm-muted)] font-mono leading-relaxed opacity-90">
              {sensitivityInfo.metrics}
            </div>
          </div>
          <div
            className={`shrink-0 self-start lg:self-center transition-opacity ${
              chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy
                ? 'pointer-events-none opacity-60'
                : ''
            }`}
            aria-busy={anomalySensitivityBusy}
          >
            <SegmentedControl
              size="sm"
              value={anomalySensitivity}
              onChange={(v) => void updateAnomalySensitivity(v as AnomalySensitivityLevel)}
              options={[
                { value: 'low', label: '低灵敏' },
                { value: 'medium', label: '中档（默认）' },
                { value: 'high', label: '高灵敏' },
              ]}
            />
          </div>
        </div>
      </div>
    );
  }

  return (
    <div className="space-y-4 text-xs">
      {/* 中国四网 ICMP 探测全局开关 */}
      <div className="hm-card p-5 flex flex-col sm:flex-row sm:items-center justify-between gap-4">
        <div className="space-y-1.5 min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <Activity className="w-4 h-4 text-hm-accent shrink-0" />
            <h3 className="font-semibold text-sm text-[var(--hm-text)]">中国四网 ICMP 探测</h3>
            <StatusPill tone={chinaISPICMPEnabled ? 'ok' : 'neutral'} className="!text-[10.5px]">
              {chinaISPICMPEnabled ? '已开启 · TCP + ICMP' : '已关闭 · 仅 TCP（默认）'}
            </StatusPill>
          </div>
          <p className="text-[11.5px] text-[var(--hm-muted)] leading-relaxed">
            默认仅探测 TCP。开启后，支持 ICMP 的四网节点会同时探测 ICMP。此开关不影响全球互测和自定义目标。
          </p>
          {showUpdatedAt && (
            <div className="text-[10.5px] text-[var(--hm-muted)] font-mono opacity-80">
              上次更新：{fmtTime(chinaISPICMPUpdatedAt)}
            </div>
          )}
        </div>
        <div className="inline-flex items-center gap-2.5 shrink-0 select-none self-start sm:self-center">
          <Switch
            size="sm"
            label=""
            aria-label="启用中国四网 ICMP 探测"
            checked={chinaISPICMPEnabled}
            disabled={chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy}
            syncEpoch={chinaISPICMPSyncEpoch}
            onChange={(checked) => void toggleChinaISPICMP(checked)}
          />
          <button
            type="button"
            disabled={chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy}
            onClick={() => void toggleChinaISPICMP(!chinaISPICMPEnabled)}
            className={`cursor-pointer disabled:opacity-50 whitespace-nowrap ${
              chinaISPICMPEnabled
                ? 'text-hm-ok font-medium'
                : 'text-[var(--hm-muted)]'
            }`}
          >
            {chinaISPICMPBusy ? '同步中…' : chinaISPICMPEnabled ? '已开启' : '已关闭'}
          </button>
        </div>
      </div>

      {/* 网络异常只关注三网高级线路开关 */}
      <div className="hm-card p-5 flex flex-col sm:flex-row sm:items-center justify-between gap-4">
        <div className="space-y-1.5 min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <ShieldCheck className="w-4 h-4 text-hm-accent shrink-0" />
            <h3 className="font-semibold text-sm text-[var(--hm-text)]">网络异常只关注三网高级线路</h3>
            <StatusPill tone={anomalyPremiumOnly ? 'ok' : 'neutral'} className="!text-[10.5px]">
              {anomalyPremiumOnly ? '已开启 · 仅三网高级线路（默认）' : '已关闭 · 全部线路'}
            </StatusPill>
          </div>
          <p className="text-[11.5px] text-[var(--hm-muted)] leading-relaxed">
            开启后，仅提示电信、联通、移动的 Direct 和 Premium 线路异常。教育网等其他线路仍会显示在地图上。
          </p>
          {showUpdatedAt && (
            <div className="text-[10.5px] text-[var(--hm-muted)] font-mono opacity-80">
              上次更新：{fmtTime(chinaISPICMPUpdatedAt)}
            </div>
          )}
        </div>
        <div className="inline-flex items-center gap-2.5 shrink-0 select-none self-start sm:self-center">
          <Switch
            size="sm"
            label=""
            aria-label="网络异常只关注三网高级线路"
            checked={anomalyPremiumOnly}
            disabled={chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy}
            syncEpoch={anomalyPremiumSyncEpoch}
            onChange={(checked) => void toggleAnomalyPremiumOnly(checked)}
          />
          <button
            type="button"
            disabled={chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy}
            onClick={() => void toggleAnomalyPremiumOnly(!anomalyPremiumOnly)}
            className={`cursor-pointer disabled:opacity-50 whitespace-nowrap ${
              anomalyPremiumOnly
                ? 'text-hm-ok font-medium'
                : 'text-[var(--hm-muted)]'
            }`}
          >
            {anomalyPremiumBusy ? '同步中…' : anomalyPremiumOnly ? '已开启' : '已关闭'}
          </button>
        </div>
      </div>

      <div className="grid grid-cols-1 lg:grid-cols-3 gap-4">
        <div className="lg:col-span-2 hm-card p-5 space-y-5">
          {/* 采集策略 */}
          <div className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Route className="w-4 h-4 text-hm-accent shrink-0" />
                <h3 className="font-semibold text-sm text-[var(--hm-text)]">中国四网 NextTrace 路由自动采集策略</h3>
              </div>
              <div className="inline-flex items-center gap-2 select-none">
                <Switch
                  size="sm"
                  label=""
                  aria-label="启用中国四网 NextTrace 路由自动采集"
                  checked={!!traceCfg.enabled}
                  onChange={(checked) => setTraceCfg({ ...traceCfg, enabled: checked })}
                />
                <span
                  onClick={() => setTraceCfg({ ...traceCfg, enabled: !traceCfg.enabled })}
                  className={`cursor-pointer ${traceCfg.enabled ? 'text-hm-ok font-medium' : 'text-[var(--hm-muted)]'}`}
                >
                  {traceCfg.enabled ? '自动采集已开启' : '自动采集已关闭'}
                </span>
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div>
                <label className="block text-[var(--hm-muted)] mb-1">采集频率</label>
                <SelectDropdown
                  size="md"
                  className="w-full"
                  value={traceFreqPreset}
                  onChange={(v) => {
                    setTraceFreqPreset(v);
                    if (v !== 'cron' && v !== 'custom_hours') {
                      setTraceCfg({ ...traceCfg, interval_hours: Number(v), cron_expr: '' });
                    }
                  }}
                  options={[
                    { value: '6', label: '每 6 小时一次' },
                    { value: '12', label: '每 12 小时一次' },
                    { value: '24', label: '每天采集一次（默认）' },
                    { value: '72', label: '每 3 天一次' },
                    { value: '168', label: '每周一次' },
                    { value: 'custom_hours', label: '自定义小时间隔' },
                    { value: 'cron', label: '自定义 Cron 表达式' },
                  ]}
                />
              </div>

              {traceFreqPreset === 'custom_hours' ? (
                <div>
                  <label className="block text-[var(--hm-muted)] mb-1">自定义间隔（小时，1~720）</label>
                  <input
                    type="number"
                    min={1}
                    max={720}
                    value={traceCfg.interval_hours || 24}
                    onChange={(e) => setTraceCfg({ ...traceCfg, interval_hours: Number(e.target.value) })}
                    className="hm-input w-full h-10 px-3 font-mono tabular-nums"
                  />
                </div>
              ) : traceFreqPreset === 'cron' ? (
                <div>
                  <label className="block text-[var(--hm-muted)] mb-1">Cron 表达式（如 0 4 * * *）</label>
                  <input
                    value={traceCfg.cron_expr || ''}
                    onChange={(e) => setTraceCfg({ ...traceCfg, cron_expr: e.target.value })}
                    placeholder="0 4 * * *"
                    className="hm-input w-full h-10 px-3 font-mono"
                  />
                </div>
              ) : null}

              {traceFreqPreset === 'cron' && (
                <div>
                  <label className="block text-[var(--hm-muted)] mb-1">调度时区</label>
                  <input
                    value={traceCfg.timezone || 'Asia/Shanghai'}
                    onChange={(e) => setTraceCfg({ ...traceCfg, timezone: e.target.value })}
                    className="hm-input w-full h-10 px-3 font-mono"
                  />
                </div>
              )}

              <div>
                <label className="block text-[var(--hm-muted)] mb-1">最大跳数 (8~36)</label>
                <input
                  type="number"
                  min={8}
                  max={36}
                  value={traceCfg.max_hops || 24}
                  onChange={(e) => setTraceCfg({ ...traceCfg, max_hops: Number(e.target.value) })}
                  className="hm-input w-full h-10 px-3 font-mono tabular-nums"
                />
              </div>

              <div>
                <label className="block text-[var(--hm-muted)] mb-1">每跳发包数 (1~4，默认 3)</label>
                <input
                  type="number"
                  min={1}
                  max={4}
                  value={traceCfg.queries || 3}
                  onChange={(e) => setTraceCfg({ ...traceCfg, queries: Number(e.target.value) })}
                  className="hm-input w-full h-10 px-3 font-mono tabular-nums"
                />
              </div>

              <div>
                <label className="block text-[var(--hm-muted)] mb-1">历史留存天数 (7~365)</label>
                <input
                  type="number"
                  min={7}
                  max={365}
                  value={traceCfg.keep_days || 90}
                  onChange={(e) => setTraceCfg({ ...traceCfg, keep_days: Number(e.target.value) })}
                  className="hm-input w-full h-10 px-3 font-mono tabular-nums"
                />
              </div>
            </div>
          </div>

          {/* NextTrace API v4 与回退设置 */}
          <div className="pt-4 border-t border-[var(--hm-border)] space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <Sparkles className="w-4 h-4 text-hm-warn shrink-0" />
                <h4 className="font-semibold text-sm text-[var(--hm-text)]">NextTrace API v4 配置</h4>
                <StatusPill tone={traceCfg.api_v4_token_configured ? 'ok' : 'neutral'}>
                  {traceCfg.api_v4_token_configured
                    ? `已启用 API v4 (${traceCfg.api_v4_token_hint || '已加密保存'})`
                    : '未配置（使用默认接口）'}
                </StatusPill>
              </div>
              <a
                href="https://api.nxtrace.org/v4/api-tokens"
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1 text-[11px] text-hm-accent hover:underline whitespace-nowrap"
              >
                获取官方 API v4 Token
                <ExternalLink className="w-3 h-3 shrink-0" />
              </a>
            </div>

            <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed">
              配置 API v4 Token 后可批量查询各跳的归属地和运营商。
            </p>

            <div className="max-w-xl">
              <label className="block text-[var(--hm-muted)] mb-1">
                NextTrace API v4 Token（可选）
              </label>
              <div className="relative">
                <input
                  type={showTraceV4Token ? 'text' : 'password'}
                  autoComplete="new-password"
                  value={traceV4TokenDraft}
                  onChange={(e) => setTraceV4TokenDraft(e.target.value)}
                  placeholder={
                    traceCfg.api_v4_token_configured
                      ? `已加密保存（${traceCfg.api_v4_token_hint || '已配置'}），留空保持不变，输入新值将覆盖`
                      : '粘贴在 api.nxtrace.org/v4/api-tokens 生成的 Token'
                  }
                  className="hm-input w-full h-10 pl-3 pr-9 font-mono"
                />
                <button
                  type="button"
                  onClick={() => setShowTraceV4Token((v) => !v)}
                  aria-label={showTraceV4Token ? '隐藏 Token' : '显示 Token'}
                  className="absolute right-2.5 top-1/2 -translate-y-1/2 text-[var(--hm-muted)] hover:text-[var(--hm-text)]"
                  title={showTraceV4Token ? '隐藏 Token' : '显示 Token'}
                >
                  {showTraceV4Token ? <EyeOff className="w-4 h-4" /> : <Eye className="w-4 h-4" />}
                </button>
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <GlassButton
                size="sm"
                material="clear"
                icon={<RefreshCw className={traceV4Testing ? 'animate-spin' : ''} />}
                iconPosition="start"
                onClick={testTraceV4Token}
                disabled={traceV4Testing || (!traceV4TokenDraft.trim() && !traceCfg.api_v4_token_configured)}
              >
                {traceV4Testing ? '验证中...' : '测试 Token / 查询配额'}
              </GlassButton>
              {traceCfg.api_v4_token_configured && (
                <GlassButton
                  size="sm"
                  material="clear"
                  tone="danger"
                  icon={<Trash2 />}
                  iconPosition="start"
                  onClick={clearTraceV4Token}
                  disabled={traceBusy}
                >
                  清除已保存 Token
                </GlassButton>
              )}
            </div>

            {traceV4TestRes && (
              <div
                className={`p-3 rounded-xl border text-xs space-y-1 ${
                  traceV4TestRes.ok
                    ? 'bg-hm-positive/12 border-hm-positive/30 text-hm-ok'
                    : 'bg-hm-negative/12 border-hm-negative/30 text-hm-error'
                }`}
              >
                <div className="flex flex-wrap items-center justify-between gap-2 font-medium">
                  <span className="inline-flex items-center gap-1.5">
                    {traceV4TestRes.ok ? (
                      <CheckCircle2 className="w-4 h-4 shrink-0" />
                    ) : (
                      <AlertTriangle className="w-4 h-4 shrink-0" />
                    )}
                    {traceV4TestRes.message}
                  </span>
                  {typeof traceV4TestRes.latency_ms === 'number' && (
                    <span className="font-mono tabular-nums text-[11px] opacity-80">{traceV4TestRes.latency_ms} ms</span>
                  )}
                </div>
                {traceV4TestRes.ok && (
                  <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-[11px] font-mono tabular-nums opacity-90 pl-5">
                    {traceV4TestRes.remaining && <span>剩余配额: {traceV4TestRes.remaining}</span>}
                    {traceV4TestRes.expires_at && <span>配额到期: {fmtTime(traceV4TestRes.expires_at)}</span>}
                    {traceV4TestRes.quota_source && <span>来源: {traceV4TestRes.quota_source}</span>}
                    {traceV4TestRes.sample_location && <span>1.1.1.1 校验: {traceV4TestRes.sample_location}</span>}
                  </div>
                )}
              </div>
            )}
          </div>

          <div className="hm-card-subtle p-3 flex flex-wrap items-center justify-between gap-2 font-mono tabular-nums text-[11px] text-[var(--hm-muted)]">
            <span>上次采集：{traceCfg.last_run_at ? fmtTime(traceCfg.last_run_at) : '—'}</span>
            <span>下次执行：{traceCfg.enabled && traceCfg.next_run_at ? fmtTime(traceCfg.next_run_at) : '—'}</span>
          </div>

          <div className="flex justify-end">
            <GlassButton
              size="sm"
              material="tinted"
              onClick={saveTraceCfg}
              disabled={traceBusy}
              className="hm-primary mobile:w-full"
            >
              {traceBusy ? '保存中...' : '保存策略与 API 配置'}
            </GlassButton>
          </div>
        </div>

        <div className="hm-card p-5 space-y-3 h-fit">
          <h4 className="font-semibold text-sm text-[var(--hm-text)]">线路标注规则（TCP）</h4>
          <div className="space-y-1.5 font-mono text-[11px]">
            {ROUTE_BADGE_RULES.map((it) => (
              <div key={it.badge} className="flex items-center justify-between gap-2 p-2 rounded-lg hm-card-subtle">
                <span className={`px-2 py-0.5 rounded-full border font-bold whitespace-nowrap shrink-0 ${routeBadgeClass(it.badge, it.tier)}`}>{it.badge}</span>
                <span className="text-[var(--hm-muted)] text-right">{it.desc}</span>
              </div>
            ))}
          </div>
        </div>
      </div>

      {/* 节点内置路由追踪能力状态：按断点条件单份挂载 */}
      <div className="hm-card p-5 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <div className="flex flex-wrap items-center gap-2">
            <Route className="w-4 h-4 text-hm-accent shrink-0" />
            <h3 className="font-semibold text-sm text-[var(--hm-text)]">节点内置路由追踪能力</h3>
            {traceNodesCheckedOnce && (
              <div className="flex flex-wrap items-center gap-1.5">
                <StatusPill tone="ok">已就绪：{readyCount}</StatusPill>
                {upgradeCount > 0 && (
                  <StatusPill tone="warn">需升级 Agent：{upgradeCount}</StatusPill>
                )}
              </div>
            )}
          </div>
          <GlassButton
            size="sm"
            material="clear"
            icon={<RefreshCw className={traceNodesLoading ? 'animate-spin' : ''} />}
            iconPosition="start"
            onClick={loadTraceNodeStatuses}
            disabled={traceNodesLoading}
          >
            {traceNodesLoading ? '刷新中...' : '刷新状态'}
          </GlassButton>
        </div>

        {traceNodesLoading && traceNodeStatuses.length === 0 ? (
          <div className="py-8 flex items-center justify-center gap-2 text-[var(--hm-muted)]">
            <RefreshCw className="w-4 h-4 animate-spin text-hm-accent" />
            正在读取全网节点路由追踪能力...
          </div>
        ) : traceNodeStatuses.length === 0 ? (
          <div className="py-6 text-center text-[var(--hm-muted)]">暂无在线可管理的节点</div>
        ) : isMobile ? (
          <div className="space-y-2 tabular-nums">
            {traceNodeStatuses.map((ns) => (
              <div key={ns.host_id} className="hm-card-subtle hm-cv-item p-3 space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-semibold text-[var(--hm-text)] truncate">
                    {ns.host_name || ns.host_id}
                  </span>
                  {renderNodeTraceStatusPill(ns, true)}
                </div>
                <div className="flex flex-wrap items-center justify-between gap-1 text-[11px] font-mono text-[var(--hm-muted)]">
                  <span>{[ns.os, ns.arch].filter(Boolean).join(' / ') || '—'}</span>
                  <span className="break-all text-[var(--hm-text)]">
                    {ns.installed ? ns.version || '内置' : ns.error || '—'}
                  </span>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="hm-table w-full text-left tabular-nums">
              <thead className="border-b border-[var(--hm-border)] text-[var(--hm-muted)]">
                <tr>
                  <th className="py-2 pr-3">节点名称</th>
                  <th className="py-2 px-3">系统 / 架构</th>
                  <th className="py-2 px-3">状态</th>
                  <th className="py-2 pl-3">可用后端</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--hm-border)]">
                {traceNodeStatuses.map((ns) => (
                  <tr key={ns.host_id} className="hm-cv-row">
                    <td className="py-2.5 pr-3 font-medium text-[var(--hm-text)] whitespace-nowrap">
                      {ns.host_name || ns.host_id}
                    </td>
                    <td className="py-2.5 px-3 font-mono text-[var(--hm-muted)] whitespace-nowrap">
                      {[ns.os, ns.arch].filter(Boolean).join(' / ') || '—'}
                    </td>
                    <td className="py-2.5 px-3 whitespace-nowrap">
                      {renderNodeTraceStatusPill(ns, false)}
                    </td>
                    <td className="py-2.5 pl-3 font-mono text-[11px] text-[var(--hm-muted)] whitespace-nowrap">
                      {ns.installed ? (
                        <span className="text-[var(--hm-text)]">{ns.version || '内置'}</span>
                      ) : (
                        <span>{ns.error || '—'}</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  );
};

export default NettraceSettingsTab;
