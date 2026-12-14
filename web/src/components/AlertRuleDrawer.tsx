import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  FlaskConical, Bell, SlidersHorizontal, Server,
  Clock, Moon, CheckCircle2, AlertTriangle, Sparkles, Search,
  ChevronDown, ChevronUp, Loader2, ShieldAlert
} from 'lucide-react';
import { GlassButton, GlassInput } from '@/components/ui/GlassPrimitives';
import { Switch } from './ui/GlassControls';
import { StatusPill } from './ui/GlassSurface';
import { apiFetch } from '../api';
import { SelectDropdown } from './SelectDropdown';
import { SegmentedControl } from './SegmentedControl';
import { Sheet } from './ui/Sheet';
import { useIsMobile } from '../hooks/useMediaQuery';
import {
  ALERT_KIND_LIST,
  ALERT_KIND_MAP,
  createEmptyRuleForm,
  EVAL_WINDOW_OPTIONS,
  describeAlertRule,
  formToRulePayload,
  type AlertFolderOption,
  type AlertHostOption,
  type AlertRule,
  type AlertRuleFormState,
  type AlertRulePreviewResult,
  type ScopeMode,
} from '../utils/alertRules';

interface AlertRuleDrawerProps {
  open: boolean;
  initialForm: AlertRuleFormState | null;
  hosts: AlertHostOption[];
  folders: AlertFolderOption[];
  channels: any[];
  saving: boolean;
  onClose: () => void;
  onSave: (payload: AlertRule) => Promise<void>;
}

// hm:if network
import { NetworkConditions, NetworkScope } from './network/NetworkRuleFields';
// hm:end

const FOR_SEC_PRESETS = [
  { label: '立即', value: 0 },
  { label: '30s', value: 30 },
  { label: '1m', value: 60 },
  { label: '2m', value: 120 },
  { label: '5m', value: 300 },
];

const COOLDOWN_PRESETS = [
  { label: '1m', value: 60 },
  { label: '5m', value: 300 },
  { label: '10m', value: 600 },
  { label: '30m', value: 1800 },
  { label: '1h', value: 3600 },
];

export const AlertRuleDrawer: React.FC<AlertRuleDrawerProps> = ({
  open,
  initialForm,
  hosts,
  folders,
  channels,
  saving,
  onClose,
  onSave,
}) => {
  const isMobile = useIsMobile();
  const [form, setForm] = useState<AlertRuleFormState | null>(initialForm);
  const [hostQuery, setHostQuery] = useState('');
  const [showExclude, setShowExclude] = useState(false);
  const [excludeQuery, setExcludeQuery] = useState('');
  const [previewing, setPreviewing] = useState(false);
  const [previewErr, setPreviewErr] = useState('');
  const [previewRes, setPreviewRes] = useState<AlertRulePreviewResult | null>(null);
  const [formErr, setFormErr] = useState('');
  const [openSections, setOpenSections] = useState<{
    condition: boolean;
    scope: boolean;
    delivery: boolean;
  }>({ condition: true, scope: false, delivery: false });
  const previewRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (open && initialForm) {
      setForm(initialForm);
      setShowExclude((initialForm.exclude_hosts?.length || 0) > 0);
      setHostQuery('');
      setExcludeQuery('');
      setPreviewRes(null);
      setPreviewErr('');
      setFormErr('');
      setOpenSections({ condition: true, scope: false, delivery: false });
    }
  }, [open, initialForm]);

  const toggleSection = (key: 'condition' | 'scope' | 'delivery') => {
    setOpenSections((prev) => ({ ...prev, [key]: !prev[key] }));
  };

  const kindOptions = useMemo(
    () =>
      ALERT_KIND_LIST.map((m) => ({
        value: m.value,
        label: m.label,
        sublabel: `${m.group} · ${m.description}`,
      })),
    []
  );

  const folderHostCount = useMemo(() => {
    const map: Record<string, number> = {};
    for (const h of hosts) {
      if (h.folder_id) {
        map[h.folder_id] = (map[h.folder_id] || 0) + 1;
      }
    }
    return map;
  }, [hosts]);

  const filteredHosts = useMemo(() => {
    const q = hostQuery.trim().toLowerCase();
    if (!q) return hosts;
    return hosts.filter((h) => h.name.toLowerCase().includes(q) || h.id.toLowerCase().includes(q));
  }, [hosts, hostQuery]);

  const filteredExcludeHosts = useMemo(() => {
    const q = excludeQuery.trim().toLowerCase();
    if (!q) return hosts;
    return hosts.filter((h) => h.name.toLowerCase().includes(q) || h.id.toLowerCase().includes(q));
  }, [hosts, excludeQuery]);

  const liveSummary = useMemo(() => {
    if (!form) return '';
    return describeAlertRule(formToRulePayload(form), {
      hosts, folders,
    });
  }, [
    form, hosts, folders,
  ]);

  if (!open || !form) return null;

  const meta = ALERT_KIND_MAP[form.kind] || ALERT_KIND_MAP.cpu_pct;

  const update = (patch: Partial<AlertRuleFormState>) => {
    setForm((prev) => (prev ? { ...prev, ...patch } : prev));
    setFormErr('');
  };

  const toggleArr = (
    field:
      | 'scope_host_ids'
      | 'scope_folder_ids'
      | 'exclude_hosts'
      // hm:if network
      | 'net_categories'
      | 'net_isps'
      | 'net_iatas'
      | 'net_families'
      | 'net_protocols'
      // hm:end
      | 'channel_ids',
    val: string
  ) => {
    const cur = form[field] || [];
    const next = cur.includes(val) ? cur.filter((x) => x !== val) : [...cur, val];
    update({ [field]: next } as Partial<AlertRuleFormState>);
  };

  const handleKindChange = (nextKind: string) => {
    const nextMeta = ALERT_KIND_MAP[nextKind] || ALERT_KIND_MAP.cpu_pct;
    const defaults = createEmptyRuleForm(nextKind);
    const isEditExisting = !!form.id;
    const nextThreshold = nextMeta.normalizeThreshold
      ? form.kind === nextKind ? nextMeta.normalizeThreshold(form.threshold) : nextMeta.defaultThreshold
      : isEditExisting ? form.threshold : defaults.threshold;
    update({
      kind: nextKind,
      threshold: nextThreshold,
      for_seconds: nextMeta.eventOnly ? 0 : (!isEditExisting ? nextMeta.defaultForSec : form.for_seconds),
      cooldown_sec: !isEditExisting ? nextMeta.defaultCooldownSec : form.cooldown_sec,
      eval_window_sec: defaults.eval_window_sec,
      // hm:if network
      compare_mode: defaults.compare_mode,
      min_abs_delta: defaults.min_abs_delta,
      metric_stat: defaults.metric_stat,
      route_aggregate_mode: nextMeta.isRoute ? 'host_isp_all' : form.route_aggregate_mode,
      route_change_type: nextMeta.isRoute ? 'label_only' : form.route_change_type,
      // hm:end
      notify_recovery: nextMeta.eventOnly ? false : form.notify_recovery,
    });
    setPreviewRes(null);
  };

  const runPreview = async () => {
    if (previewing) return;
    setPreviewing(true);
    setPreviewErr('');
    try {
      const payload = formToRulePayload(form);
      const res = await apiFetch<AlertRulePreviewResult>('/api/v1/alerts/rules/preview', {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      setPreviewRes(res);
      setTimeout(() => {
        const el = previewRef.current;
        if (!el) return;
        const scroller = el.closest('.overflow-y-auto') as HTMLElement | null;
        if (scroller) {
          const targetTop = el.getBoundingClientRect().top - scroller.getBoundingClientRect().top + scroller.scrollTop - 88;
          scroller.scrollTo({ top: Math.max(0, targetTop), behavior: 'smooth' });
        } else {
          el.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
      }, 60);
    } catch (e: any) {
      setPreviewErr(e.message || '规则试算失败');
    } finally {
      setPreviewing(false);
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (saving) return;
    if (!form.name.trim()) {
      setFormErr('请填写规则名称');
      return;
    }
    if (form.quiet_enabled && (!/^\d{2}:\d{2}$/.test(form.quiet_start) || !/^\d{2}:\d{2}$/.test(form.quiet_end))) {
      setFormErr('免打扰时段格式须为 HH:MM（例如 23:00）');
      return;
    }
    setFormErr('');
    try {
      await onSave(formToRulePayload(form));
    } catch (ex: any) {
      setFormErr(ex.message || '保存告警规则失败');
    }
  };

  const chipClass = (active: boolean, tone: 'sky' | 'violet' | 'rose' = 'sky') => {
    const base = 'px-2.5 py-1 mobile:min-h-8 rounded-full border text-xs transition inline-flex items-center whitespace-nowrap';
    if (!active) {
      return `${base} border-[var(--hm-border)] bg-[var(--hm-surface-2)] text-[var(--hm-muted)] hover:text-[var(--hm-text)] hover:border-[var(--hm-border-strong)]`;
    }
    if (tone === 'violet') {
      return `${base} border-hm-violet/45 bg-hm-violet/14 text-hm-violet font-medium`;
    }
    if (tone === 'rose') {
      return `${base} border-hm-negative/45 bg-hm-negative/14 text-hm-error font-medium`;
    }
    return `${base} border-hm-accent/45 bg-hm-accent/12 text-hm-accent font-medium`;
  };

  // 分节展开判定：PC 始终展开（零回归），移动端支持手风琴折叠
  const showCondSection = !isMobile || openSections.condition;
  const showScopeSection = !isMobile || openSections.scope;
  const showDeliverySection = !isMobile || openSections.delivery;

  // 移动端折叠态简洁摘要
  const scopeSummaryBadge =
    form.scope_mode === 'all'
      ? `全集群 (${hosts.length})`
      : form.scope_mode === 'folders'
        ? `${form.scope_folder_ids.length} 个分组`
        : `${form.scope_host_ids.length} 台主机`;

  const deliverySummaryBadge = `${form.cooldown_sec}s 冷却${form.quiet_enabled ? ` · 静默 ${form.quiet_start}-${form.quiet_end}` : ''}`;

  return (
    <Sheet
      open={open}
      onClose={onClose}
      variant="full"
      desktop="drawer-right"
      desktopMaxWidth="max-w-2xl"
      closeLabel="取消"
      bodyClassName="p-0"
      title={
        isMobile ? (
          <span className="truncate">{form.name.trim() || (form.id ? '编辑告警规则' : '新建告警规则')}</span>
        ) : (
          <div className="flex items-center gap-2.5 min-w-0">
            <span className="w-8 h-8 rounded-[10px] bg-hm-accent/12 border border-hm-accent/26 flex items-center justify-center text-hm-accent shrink-0">
              <Bell className="w-4 h-4" />
            </span>
            <div className="min-w-0 font-semibold text-base text-[var(--hm-text)] truncate">
              {form.id ? '编辑告警规则' : '新建告警规则'}
            </div>
          </div>
        )
      }
      headerActions={
        isMobile ? (
          <GlassButton
            type="submit"
            form="hm-alert-rule-form"
            size="sm"
            material="tinted"
            disabled={saving}
            className="hm-primary"
          >
            {saving ? '保存中' : '保存'}
          </GlassButton>
        ) : undefined
      }
      footer={
        <>
          {/* 桌面端底部操作栏 */}
          <div className="hidden md:flex flex-wrap items-center justify-between gap-3">
            <GlassButton
              size="sm"
              onClick={runPreview}
              disabled={previewing}
              icon={previewing ? <Loader2 className="animate-spin" /> : <FlaskConical />}
              iconPosition="start"
            >
              {previewing ? '试算中...' : '试算当前命中'}
            </GlassButton>

            <div className="flex items-center gap-2">
              <div className="inline-flex items-center gap-2 mr-2 text-xs text-[var(--hm-text)] select-none">
                <Switch
                  size="sm"
                  label=""
                  aria-label="启用告警规则"
                  checked={form.enabled}
                  onChange={(checked) => update({ enabled: checked })}
                />
                <span>启用规则</span>
              </div>
              <GlassButton size="sm" onClick={onClose}>
                取消
              </GlassButton>
              <GlassButton
                type="submit"
                form="hm-alert-rule-form"
                size="sm"
                material="tinted"
                disabled={saving}
                className="hm-primary"
              >
                {saving ? '保存中...' : form.id ? '保存修改' : '创建规则'}
              </GlassButton>
            </div>
          </div>

          {/* 移动端吸底栏：突出保留「试算当前命中」按钮 + 启用开关 + 保存 */}
          <div className="md:hidden space-y-2.5">
            <div className="flex items-center justify-between gap-2 text-xs">
              <div className="inline-flex items-center gap-2 text-[var(--hm-text)] select-none">
                <Switch
                  size="sm"
                  label=""
                  aria-label="保存后立即启用该告警规则"
                  checked={form.enabled}
                  onChange={(checked) => update({ enabled: checked })}
                />
                <span>保存后立即启用该规则</span>
              </div>
              {previewRes && (
                <StatusPill tone={previewRes.matched_count > 0 ? 'error' : 'ok'}>
                  试算命中 {previewRes.matched_count} 项
                </StatusPill>
              )}
            </div>
            <div className="flex items-center gap-2">
              <GlassButton
                size="md"
                onClick={runPreview}
                disabled={previewing}
                icon={previewing ? <Loader2 className="animate-spin" /> : <FlaskConical />}
                iconPosition="start"
                className="flex-1"
              >
                {previewing ? '试算中...' : '试算当前命中'}
              </GlassButton>
              <GlassButton
                type="submit"
                form="hm-alert-rule-form"
                size="md"
                material="tinted"
                disabled={saving}
                className="flex-1 hm-primary"
              >
                {saving ? '保存中...' : form.id ? '保存修改' : '创建规则'}
              </GlassButton>
            </div>
          </div>
        </>
      }
    >
      <form
        id="hm-alert-rule-form"
        onSubmit={handleSubmit}
        className="text-xs"
      >
        {/* 实时人话摘要预览条：滚动时常驻吸顶，边滚边改参数实时预览语义变化 */}
        <div className="sticky top-0 z-10 px-4 md:px-5 py-3 bg-[var(--hm-surface)]/95 backdrop-blur border-b border-[var(--hm-border)]">
          <div className="px-3 py-2 rounded-xl hm-card-subtle text-xs flex items-start gap-2">
            <Sparkles className="w-3.5 h-3.5 text-hm-accent shrink-0 mt-0.5" />
            <div className="min-w-0 leading-relaxed text-[var(--hm-text)] break-words">
              <span className="text-[var(--hm-muted)] mr-1">规则语义：</span>
              {liveSummary}
            </div>
          </div>
        </div>

        <div className="px-4 md:px-5 py-4 space-y-4 md:space-y-5">
        {formErr && (
          <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error flex items-center gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0" />
            <span className="break-words">{formErr}</span>
          </div>
        )}

        {/* 区块 1：基础信息（始终展开） */}
        <section className="space-y-2.5">
          <div className="flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--hm-muted)]">
            <ShieldAlert className="w-3.5 h-3.5 text-hm-accent" />
            1. 基础信息
          </div>
          <div className="hm-card-subtle p-3.5 md:p-4 space-y-3.5">
            <div>
              <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">规则名称 *</label>
              <input
                required
                value={form.name}
                onChange={(e) => update({ name: e.target.value })}
                placeholder="例如 节点离线或流量超额"
                className="hm-input w-full h-10 px-3 text-sm"
              />
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 items-start">
              <div className="sm:col-span-2">
                <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">触发指标类型</label>
                <SelectDropdown
                  size="md"
                  searchable
                  className="w-full"
                  sheetTitle="选择触发指标类型"
                  value={form.kind}
                  onChange={handleKindChange}
                  options={kindOptions}
                />
                <p className="mt-1 text-[11px] text-[var(--hm-muted)] leading-relaxed">{meta.description}</p>
              </div>

              <div>
                <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">告警级别</label>
                <SegmentedControl
                  size="sm"
                  fill
                  value={form.severity}
                  onChange={(v) => update({ severity: v as AlertRuleFormState['severity'] })}
                  options={[
                    { value: 'info', label: '提示' },
                    { value: 'warning', label: '警告' },
                    { value: 'critical', label: '严重' },
                  ]}
                />
              </div>
            </div>
          </div>
        </section>

        {/* 区块 2：触发条件（移动端可折叠，默认展开；PC 始终展开） */}
        <section className="space-y-2.5">
          {isMobile ? (
            <button
              type="button"
              onClick={() => toggleSection('condition')}
              className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center justify-between gap-2 text-left"
            >
              <span className="flex items-center gap-2 text-xs font-semibold text-[var(--hm-text)]">
                <SlidersHorizontal className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                <span>2. 触发条件</span>
              </span>
              <span className="inline-flex items-center gap-1.5 text-[11px] text-[var(--hm-muted)] shrink-0">
                <span>{meta.shortLabel || form.kind}</span>
                {showCondSection ? <ChevronUp className="w-4 h-4" /> : <ChevronDown className="w-4 h-4" />}
              </span>
            </button>
          ) : (
            <div className="flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--hm-muted)]">
              <SlidersHorizontal className="w-3.5 h-3.5 text-hm-accent" />
              2. 触发条件
            </div>
          )}

          {showCondSection && (
            <div className="hm-card-subtle p-3.5 md:p-4 space-y-4">
              {/* hm:if network */}
              <NetworkConditions form={form} update={update} chipClass={chipClass} clearPreview={() => setPreviewRes(null)} />
              {/* hm:end */}

              {/* D. 入站异常流量 */}
              {form.kind === 'inbound_bandwidth_anomaly' && (
                <div className="space-y-3">
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">入站带宽阈值 (Mbps)</label>
                      <input
                        type="number"
                        inputMode="decimal"
                        step="10"
                        min={1}
                        value={form.threshold}
                        onChange={(e) => update({ threshold: Number(e.target.value) })}
                        className="hm-input w-full h-9 mobile:h-10 px-3 text-sm font-mono tabular-nums"
                      />
                    </div>
                    <div>
                      <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">出站/入站最大比率 (TX &lt; k×RX)</label>
                      <input
                        type="number"
                        inputMode="decimal"
                        step="0.05"
                        min={0.1}
                        max={2}
                        value={form.secondary_val}
                        onChange={(e) => update({ secondary_val: Number(e.target.value) })}
                        className="hm-input w-full h-9 mobile:h-10 px-3 text-sm font-mono tabular-nums"
                      />
                    </div>
                  </div>
                  <div>
                    <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">评估平滑窗口（抗瞬时毛刺）</label>
                    <div className="flex flex-wrap gap-1.5">
                      {EVAL_WINDOW_OPTIONS.map((opt) => (
                        <button
                          key={opt.value}
                          type="button"
                          onClick={() => update({ eval_window_sec: opt.value })}
                          className={chipClass(form.eval_window_sec === opt.value)}
                        >
                          {opt.label}
                        </button>
                      ))}
                    </div>
                    <p className="mt-1.5 text-[11px] text-[var(--hm-muted)]">
                      开启均值窗口后，须窗口内平均入站速率达标且持续满下方防抖时长（推荐 ≥300 Mbps、持续 ≥5 分钟）才会告警，有效避免日常备份或拉取镜像误报。
                    </p>
                  </div>
                </div>
              )}

              {/* E. 其余通用数值阈值类 */}
              {!meta.supportsDynamicBaseline && !meta.eventOnly && !meta.normalizeThreshold && form.kind !== 'inbound_bandwidth_anomaly' && (
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <div>
                    <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">
                      {meta.thresholdInput?.label ?? `触发阈值 (${meta.unit})`}
                    </label>
                    <div className="relative">
                      <input
                        type="number"
                        inputMode="decimal"
                        step={meta.thresholdInput?.step ?? 0.5}
                        min={0}
                        value={form.threshold}
                        onChange={(e) => update({ threshold: Number(e.target.value) })}
                        className="hm-input w-full h-10 pl-3 pr-12 text-sm font-mono tabular-nums"
                      />
                      {meta.unit && (
                        <span className="absolute right-3 top-1/2 -translate-y-1/2 text-[11px] text-[var(--hm-muted)] font-mono">
                          {meta.unit}
                        </span>
                      )}
                    </div>
                  </div>
                </div>
              )}

            </div>
          )}
        </section>

        {/* 区块 3：生效范围（移动端可折叠，PC 始终展开） */}
        <section className="space-y-2.5">
          {isMobile ? (
            <button
              type="button"
              onClick={() => toggleSection('scope')}
              className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center justify-between gap-2 text-left"
            >
              <span className="flex items-center gap-2 text-xs font-semibold text-[var(--hm-text)]">
                <Server className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                <span>3. 范围与维度筛选</span>
              </span>
              <span className="inline-flex items-center gap-1.5 text-[11px] text-[var(--hm-muted)] shrink-0">
                <span>{scopeSummaryBadge}</span>
                {showScopeSection ? <ChevronUp className="w-4 h-4" /> : <ChevronDown className="w-4 h-4" />}
              </span>
            </button>
          ) : (
            <div className="flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--hm-muted)]">
              <Server className="w-3.5 h-3.5 text-hm-accent" />
              3. 生效范围与维度筛选
            </div>
          )}

          {showScopeSection && (
            <div className="hm-card-subtle p-3.5 md:p-4 space-y-4">
              {/* 主机范围切换 */}
              <div>
                <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">适用主机范围</label>
                <SegmentedControl
                  size="sm"
                  fill={isMobile}
                  value={form.scope_mode}
                  onChange={(v) => update({ scope_mode: v as ScopeMode })}
                  options={[
                    { value: 'all', label: `全集群 (${hosts.length})` },
                    { value: 'folders', label: `按分组 (${folders.length})` },
                    { value: 'hosts', label: '指定主机' },
                  ]}
                />
              </div>

              {form.scope_mode === 'folders' && (
                <div>
                  {folders.length === 0 ? (
                    <p className="text-[11px] text-[var(--hm-muted)]">暂无主机分组，请先在节点页创建分组或切换为「指定主机」。</p>
                  ) : (
                    <div className="flex flex-wrap gap-1.5">
                      {folders.map((f) => {
                        const active = form.scope_folder_ids.includes(f.id);
                        const cnt = folderHostCount[f.id] || 0;
                        return (
                          <button
                            type="button"
                            key={f.id}
                            onClick={() => toggleArr('scope_folder_ids', f.id)}
                            className={chipClass(active)}
                          >
                            {f.name} <span className="opacity-70 ml-1">({cnt})</span>
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>
              )}

              {form.scope_mode === 'hosts' && (
                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <GlassInput
                      size="sm"
                      value={hostQuery}
                      onValueChange={setHostQuery}
                      start={<Search />}
                      clearLabel="清空"
                      placeholder="搜索主机名称..."
                      aria-label="搜索主机名称"
                      className="flex-1 w-full"
                    />
                    {form.scope_host_ids.length > 0 && (
                      <button
                        type="button"
                        onClick={() => update({ scope_host_ids: [] })}
                        className="text-[11px] text-[var(--hm-muted)] hover:text-hm-error shrink-0 tabular-nums transition"
                      >
                        已选 {form.scope_host_ids.length} 台 · 清空
                      </button>
                    )}
                  </div>
                  <div className="hm-card-subtle flex flex-wrap gap-1.5 max-h-44 overflow-y-auto p-2.5">
                    {filteredHosts.map((h) => (
                      <button
                        type="button"
                        key={h.id}
                        onClick={() => toggleArr('scope_host_ids', h.id)}
                        className={chipClass(form.scope_host_ids.includes(h.id))}
                      >
                        {h.name}
                      </button>
                    ))}
                  </div>
                </div>
              )}

              {/* 排除特定主机（全集群或按分组时可用） */}
              {form.scope_mode !== 'hosts' && hosts.length > 0 && (
                <div className="pt-1 border-t border-[var(--hm-border)]">
                  <button
                    type="button"
                    onClick={() => setShowExclude((v) => !v)}
                    className="inline-flex items-center gap-1.5 min-h-9 text-[11px] text-[var(--hm-muted)] hover:text-[var(--hm-text)]"
                  >
                    {showExclude ? <ChevronUp className="w-3.5 h-3.5" /> : <ChevronDown className="w-3.5 h-3.5" />}
                    排除特定主机（如测试机/家宽机）
                    {form.exclude_hosts.length > 0 && (
                      <StatusPill tone="error" className="text-[10px] py-0 px-1.5">
                        已排除 {form.exclude_hosts.length} 台
                      </StatusPill>
                    )}
                  </button>
                  {showExclude && (
                    <div className="mt-2 space-y-2">
                      <GlassInput
                        size="sm"
                        value={excludeQuery}
                        onValueChange={setExcludeQuery}
                        start={<Search />}
                        clearLabel="清空"
                        placeholder="搜索要排除的主机..."
                        aria-label="搜索要排除的主机"
                        className="w-full"
                      />
                      <div className="hm-card-subtle flex flex-wrap gap-1.5 max-h-36 overflow-y-auto p-2.5">
                        {filteredExcludeHosts.map((h) => (
                          <button
                            type="button"
                            key={h.id}
                            onClick={() => toggleArr('exclude_hosts', h.id)}
                            className={chipClass(form.exclude_hosts.includes(h.id), 'rose')}
                          >
                            {h.name}
                          </button>
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              )}

              {/* hm:if network */}
              <NetworkScope form={form} chipClass={chipClass} toggleArr={toggleArr} />
              {/* hm:end */}

            </div>
          )}
        </section>

        {/* 区块 4：防抖、冷却与通知策略（移动端可折叠，PC 始终展开） */}
        <section className="space-y-2.5">
          {isMobile ? (
            <button
              type="button"
              onClick={() => toggleSection('delivery')}
              className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center justify-between gap-2 text-left"
            >
              <span className="flex items-center gap-2 text-xs font-semibold text-[var(--hm-text)]">
                <Clock className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                <span>4. 防抖与通知</span>
              </span>
              <span className="inline-flex items-center gap-1.5 text-[11px] text-[var(--hm-muted)] shrink-0">
                <span className="truncate max-w-[160px]">{deliverySummaryBadge}</span>
                {showDeliverySection ? <ChevronUp className="w-4 h-4" /> : <ChevronDown className="w-4 h-4" />}
              </span>
            </button>
          ) : (
            <div className="flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--hm-muted)]">
              <Clock className="w-3.5 h-3.5 text-hm-accent" />
              4. 防抖、降噪与通知投递
            </div>
          )}

          {showDeliverySection && (
            <div className="hm-card-subtle p-3.5 md:p-4 space-y-4">
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                {!meta.eventOnly && (
                  <div className="space-y-1.5">
                    <label className="block text-[var(--hm-muted)] font-medium">防抖持续时间 (秒)</label>
                    <input
                      type="number"
                      inputMode="numeric"
                      min={0}
                      value={form.for_seconds}
                      onChange={(e) => update({ for_seconds: Number(e.target.value) })}
                      className="hm-input w-full h-9 mobile:h-10 px-3 text-sm font-mono tabular-nums"
                    />
                    <div className="flex flex-wrap gap-1.5">
                      {FOR_SEC_PRESETS.map((p) => (
                        <button
                          type="button"
                          key={p.value}
                          onClick={() => update({ for_seconds: p.value })}
                          className={`hm-pill-btn px-2.5 py-1 text-[11px] font-mono ${
                            form.for_seconds === p.value ? 'hm-pill-btn-active' : ''
                          }`}
                        >
                          {p.label}
                        </button>
                      ))}
                    </div>
                  </div>
                )}

                <div className="space-y-1.5">
                  <label className="block text-[var(--hm-muted)] font-medium">告警冷却间隔 (秒)</label>
                  <input
                    type="number"
                    inputMode="numeric"
                    min={0}
                    value={form.cooldown_sec}
                    onChange={(e) => update({ cooldown_sec: Number(e.target.value) })}
                    className="hm-input w-full h-9 mobile:h-10 px-3 text-sm font-mono tabular-nums"
                  />
                  <div className="flex flex-wrap gap-1.5">
                    {COOLDOWN_PRESETS.map((p) => (
                      <button
                        type="button"
                        key={p.value}
                        onClick={() => update({ cooldown_sec: p.value })}
                        className={`hm-pill-btn px-2.5 py-1 text-[11px] font-mono ${
                          form.cooldown_sec === p.value ? 'hm-pill-btn-active' : ''
                        }`}
                      >
                        {p.label}
                      </button>
                    ))}
                  </div>
                </div>
              </div>

              {channels.length > 0 && (
                <div>
                  <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">指定通知渠道（留空 = 全部启用渠道）</label>
                  <div className="flex flex-wrap gap-1.5">
                    {channels.map((ch) => (
                      <button
                        type="button"
                        key={ch.id}
                        onClick={() => toggleArr('channel_ids', ch.id)}
                        className={chipClass(form.channel_ids.includes(ch.id), 'violet')}
                      >
                        {ch.name}
                      </button>
                    ))}
                  </div>
                </div>
              )}

              {/* 恢复通知开关 & 每日免打扰时段 */}
              <div className="pt-2 border-t border-[var(--hm-border)] space-y-3">
                {!meta.eventOnly && (
                  <div className="flex items-center justify-between gap-3 min-h-10">
                    <div>
                      <div className="text-xs font-medium text-[var(--hm-text)]">故障恢复时发送恢复通知</div>
                      <div className="text-[11px] text-[var(--hm-muted)]">关闭后恢复事件仍会记录在事件列表，但不再推送外部渠道</div>
                    </div>
                    <Switch
                      size="sm"
                      label=""
                      aria-label="故障恢复时发送恢复通知"
                      checked={form.notify_recovery}
                      onChange={(checked) => update({ notify_recovery: checked })}
                    />
                  </div>
                )}

                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-3 min-h-10">
                    <div className="flex items-center gap-2">
                      <Moon className="w-3.5 h-3.5 text-hm-violet dark:text-[#7D7AFF] shrink-0" />
                      <div>
                        <div className="text-xs font-medium text-[var(--hm-text)]">每日免打扰静默时段</div>
                        <div className="text-[11px] text-[var(--hm-muted)]">时段内事件仍正常落库，但不推送外部通知（支持跨午夜，如 23:00 - 07:00）</div>
                      </div>
                    </div>
                    <Switch
                      size="sm"
                      label=""
                      aria-label="启用每日免打扰静默时段"
                      checked={form.quiet_enabled}
                      onChange={(checked) => update({ quiet_enabled: checked })}
                    />
                  </div>

                  {form.quiet_enabled && (
                    <div className="flex flex-wrap items-center gap-2 md:pl-5 pt-1">
                      <input
                        type="time"
                        value={form.quiet_start}
                        onChange={(e) => update({ quiet_start: e.target.value })}
                        className="hm-input h-8 mobile:h-10 px-2.5 font-mono text-xs tabular-nums"
                      />
                      <span className="text-[var(--hm-muted)]">至</span>
                      <input
                        type="time"
                        value={form.quiet_end}
                        onChange={(e) => update({ quiet_end: e.target.value })}
                        className="hm-input h-8 mobile:h-10 px-2.5 font-mono text-xs tabular-nums"
                      />
                      <StatusPill tone="neutral" className="font-mono text-[10px]">
                        {form.quiet_timezone || 'Asia/Shanghai'}
                      </StatusPill>
                    </div>
                  )}
                </div>
              </div>
            </div>
          )}
        </section>

        {/* 试算预览结果面板（390px 竖屏清晰可读，禁止截断命中明细） */}
        {(previewRes || previewErr) && (
          <section ref={previewRef} className="space-y-2">
            <div className="flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--hm-muted)]">
              <FlaskConical className="w-3.5 h-3.5 text-hm-ok" />
              规则实时试算结果（只读，不落库、不发通知）
            </div>
            {previewErr ? (
              <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs break-words">
                {previewErr}
              </div>
            ) : previewRes ? (
              <div className="hm-card-subtle p-3.5 md:p-4 space-y-3 border border-hm-accent/30">
                <div className="grid grid-cols-3 md:flex md:flex-wrap items-stretch md:items-center gap-2 text-xs tabular-nums">
                  <div className="px-2.5 py-2 md:py-1 rounded-[10px] bg-hm-accent/12 text-hm-accent font-medium text-center md:text-left">
                    <div className="text-[10px] opacity-80 md:hidden">覆盖主机</div>
                    <div className="font-bold md:font-medium">
                      <span className="hidden md:inline">覆盖 </span>
                      {previewRes.covered_hosts}
                      <span className="hidden md:inline"> 台主机</span>
                      <span className="md:hidden text-[11px] font-normal"> 台</span>
                    </div>
                  </div>
                  <div className="px-2.5 py-2 md:py-1 rounded-[10px] hm-chip-neutral border text-center md:text-left">
                    <div className="text-[10px] opacity-80 md:hidden">评估对象</div>
                    <div className="font-bold md:font-normal">
                      <span className="hidden md:inline">评估 </span>
                      {previewRes.covered_targets}
                      <span className="hidden md:inline"> 个对象</span>
                      <span className="md:hidden text-[11px] font-normal"> 项</span>
                    </div>
                  </div>
                  <div
                    className={`px-2.5 py-2 md:py-1 rounded-[10px] font-semibold text-center md:text-left ${
                      previewRes.matched_count > 0
                        ? 'bg-hm-negative/14 text-hm-error'
                        : 'bg-hm-positive/14 text-hm-ok'
                    }`}
                  >
                    <div className="text-[10px] opacity-85 md:hidden">当前命中</div>
                    <div>
                      <span className="hidden md:inline">当前命中 </span>
                      {previewRes.matched_count}
                      <span className="text-[11px] font-normal"> 项</span>
                    </div>
                  </div>
                </div>

                {previewRes.note && (
                  <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed break-words">{previewRes.note}</p>
                )}

                {previewRes.matches?.length > 0 ? (
                  <div className="space-y-1.5">
                    <div className="text-[11px] font-medium text-hm-error tabular-nums">立即命中列表 ({previewRes.matches.length})：</div>
                    <div className="space-y-1.5 max-h-56 overflow-y-auto">
                      {previewRes.matches.map((m, idx) => (
                        <div key={idx} className="p-2.5 rounded-[12px] bg-hm-negative/10 border border-hm-negative/25 text-xs leading-relaxed text-[var(--hm-text)] break-words">
                          {m.summary}
                        </div>
                      ))}
                    </div>
                  </div>
                ) : (
                  <div className="flex items-start gap-2 text-hm-ok text-xs leading-relaxed">
                    <CheckCircle2 className="w-4 h-4 shrink-0 mt-0.5" />
                    <span>当前所有覆盖对象均处于健康阈值内，保存后不会立即产生误报。</span>
                  </div>
                )}

                {previewRes.top_near?.length > 0 && (
                  <div className="space-y-1.5 pt-2 border-t border-[var(--hm-border)]">
                    <div className="text-[11px] font-medium text-[var(--hm-muted)] tabular-nums">最接近阈值的 Top {previewRes.top_near.length}（便于微调阈值）：</div>
                    <div className="space-y-1.5">
                      {previewRes.top_near.map((m, idx) => (
                        <div key={idx} className="px-2.5 py-2 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)] text-[11px] text-[var(--hm-text)] leading-relaxed break-words">
                          {m.summary}
                        </div>
                      ))}
                    </div>
                  </div>
                )}
              </div>
            ) : null}
          </section>
        )}
        </div>
      </form>
    </Sheet>
  );
};
