import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  Bell, Plus, Trash2, Send, ShieldAlert, Webhook, CheckCircle2,
  Check, VolumeX, Pencil, RefreshCw, Info, Copy, Sparkles, Search, Moon, MoreHorizontal,
  ChevronDown, Clock
} from 'lucide-react';
import { GlassButton, GlassInput } from '@/components/ui/GlassPrimitives';
import { Switch } from '../components/ui/GlassControls';
import { GlassKpiCard, StatusPill, ConfirmGlassDialog, notify, type StatusTone } from '../components/ui/GlassSurface';
import { apiFetch, REVALIDATE, fmtTime } from '../api';
import { SelectDropdown } from '../components/SelectDropdown';
import { SegmentedControl } from '../components/SegmentedControl';
import { AlertRuleDrawer } from '../components/AlertRuleDrawer';
import { Sheet } from '../components/ui/Sheet';
import { useIncidentPages } from '../hooks/useIncidentPages';
import { useIsMobile } from '../hooks/useMediaQuery';
import {
  ALERT_KIND_MAP,
  ALERT_RULE_PRESETS,
  OPERATIONS_GROUP,
  createEmptyRuleForm,
  describeAlertRule,
  parseIncidentHighlights,
  presetToForm,
  ruleToForm,
  type AlertFolderOption,
  type AlertHostOption,
  type AlertRule,
  type AlertRuleKindMeta,
  type AlertRuleFormState,
  type AlertRulePreset,
} from '../utils/alertRules';

const channelSettings = {
  webhook: { value: 'webhook', label: 'Webhook（支持 HMAC-SHA256 签名）' },
  mention: 'mention',
  mentionLabel: '@ 提及（可选）',
};

function channelMention(config?: Record<string, string>) {
  return config?.[channelSettings.mention] || config?.mention || '';
}

const emptyChannelForm = () => ({
  id: '',
  name: '',
  kind: 'telegram',
  enabled: true,
  bot_token: '',
  chat_id: '',
  proxy_url: '',
  mention: '',
  webhook_url: '',
  hmac_secret: '',
});

function incidentStateMeta(state: string): { label: string; tone: StatusTone; pulse?: boolean } {
  switch (state) {
    case 'firing':
      return { label: '告警中', tone: 'error', pulse: true };
    case 'pending':
      return { label: '待触发', tone: 'warn', pulse: true };
    case 'resolved':
      return { label: '已恢复', tone: 'ok' };
    case 'notified':
      return { label: '已通知', tone: 'info' };
    default:
      return { label: state || '未知', tone: 'neutral' };
  }
}

interface AlertsPageProps {
  hosts?: any[];
  embedded?: boolean;
  focusIntent?: {
    subTab: 'incidents';
    incFilter: 'firing';
    nonce: number;
  } | null;
  onConsumedFocus?: () => void;
  onRefreshFleet?: () => void | Promise<unknown>;
}

export const AlertsPage: React.FC<AlertsPageProps> = ({
  hosts = [],
  embedded = false,
  focusIntent = null,
  onConsumedFocus,
  onRefreshFleet,
}) => {
  const isMobile = useIsMobile();
  const [tab, setTab] = useState<'incidents' | 'rules' | 'channels'>(() => focusIntent?.subTab || 'incidents');
  const incidents = useIncidentPages(focusIntent?.incFilter || 'all');
  const { page, first: firstIncidentPage } = incidents;
  const incFilter = page?.filter ?? focusIntent?.incFilter ?? 'all';
  const incidentListRef = useRef<HTMLDivElement>(null);
  const lastFocusNonceRef = useRef<number>(0);
  const initialFocusNonceRef = useRef<number | null>(focusIntent ? focusIntent.nonce : null);
  const [ruleSearch, setRuleSearch] = useState('');
  const [ruleGroupFilter, setRuleGroupFilter] = useState<'all' | AlertRuleKindMeta['group']>('all');
  const [ruleActionTarget, setRuleActionTarget] = useState<AlertRule | null>(null);
  const [openSilenceRuleId, setOpenSilenceRuleId] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);

  const [rules, setRules] = useState<AlertRule[]>([]);
  const [channels, setChannels] = useState<any[]>([]);
  const [folders, setFolders] = useState<AlertFolderOption[]>([]);

  const [msg, setMsg] = useState('');
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState('');
  const [ruleSyncEpoch, setRuleSyncEpoch] = useState<Record<string, number>>({});

  // 右侧抽屉状态
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerInitial, setDrawerInitial] = useState<AlertRuleFormState | null>(null);
  const [chForm, setChForm] = useState<any>(() => emptyChannelForm());
  const [deleteRuleTarget, setDeleteRuleTarget] = useState<AlertRule | null>(null);
  const [deleteChannelTarget, setDeleteChannelTarget] = useState<any | null>(null);

  useEffect(() => {
    if (!openSilenceRuleId) return;
    const onMouseDown = (e: MouseEvent) => {
      const target = e.target as HTMLElement | null;
      if (!target?.closest(`[data-silence-menu-root="${openSilenceRuleId}"]`)) {
        setOpenSilenceRuleId(null);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpenSilenceRuleId(null);
    };
    document.addEventListener('mousedown', onMouseDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onMouseDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [openSilenceRuleId]);

  const hostOptions: AlertHostOption[] = useMemo(
    () =>
      hosts.map((x: any) => {
        const h = x.host || x;
        return {
          id: h.id,
          name: h.name || h.id,
          folder_id: h.folder_id || '',
        };
      }),
    [hosts]
  );

  const loadSeqRef = useRef(0);
  const loadAll = async (refresh = false) => {
    const seq = ++loadSeqRef.current;
    const options = refresh ? REVALIDATE : undefined;
    setErr('');
    setRefreshing(true);
    try {
      const results = await Promise.allSettled([
        incidents.reload(),
        apiFetch<AlertRule[]>('/api/v1/alerts/rules', options),
        apiFetch<any[]>('/api/v1/alerts/channels', options),
        apiFetch<AlertFolderOption[]>('/api/v1/folders?kind=hosts', options),
      ]);
      if (seq !== loadSeqRef.current) return;
      if (results[1].status === 'fulfilled') setRules(results[1].value || []);
      if (results[2].status === 'fulfilled') setChannels(results[2].value || []);
      if (results[3].status === 'fulfilled') setFolders(results[3].value || []);
      const coreErr = results.slice(1, 3).find((r) => r.status === 'rejected') as PromiseRejectedResult | undefined;
      if (coreErr) setErr(coreErr.reason?.message || '部分告警数据加载失败');
    } finally {
      if (seq === loadSeqRef.current) setRefreshing(false);
    }
  };

  useEffect(() => {
    void loadAll(!!initialFocusNonceRef.current);
  }, []);

  // 响应顶栏「N 告警」或总览页活跃告警卡的跳转意图，直达活跃告警并刷新最新状态
  useEffect(() => {
    if (!focusIntent || focusIntent.nonce === lastFocusNonceRef.current) return;
    const isInitialMountConsume = initialFocusNonceRef.current === focusIntent.nonce;
    initialFocusNonceRef.current = null;
    lastFocusNonceRef.current = focusIntent.nonce;
    setTab(focusIntent.subTab);
    if (!isInitialMountConsume) {
      void firstIncidentPage(focusIntent.incFilter);
    }
    onConsumedFocus?.();
  }, [focusIntent, onConsumedFocus, firstIncidentPage]);

  const openCreateDrawer = () => {
    setDrawerInitial(createEmptyRuleForm());
    setDrawerOpen(true);
  };

  const openPresetDrawer = (preset: AlertRulePreset) => {
    setDrawerInitial(presetToForm(preset));
    setDrawerOpen(true);
  };

  const openEditDrawer = (r: AlertRule) => {
    setDrawerInitial(ruleToForm(r));
    setDrawerOpen(true);
  };

  const openCopyDrawer = (r: AlertRule) => {
    setDrawerInitial(ruleToForm(r, { asCopy: true }));
    setDrawerOpen(true);
  };

  const saveRuleFromDrawer = async (payload: AlertRule) => {
    setBusy('saveRule');
    setErr('');
    setMsg('');
    try {
      const { id, ...body } = payload;
      if (id) {
        await apiFetch(`/api/v1/alerts/rules/${id}`, { method: 'PUT', body: JSON.stringify(body) });
        const text = `告警规则「${body.name}」已更新`;
        setMsg(text);
        notify.success('规则已更新', text);
      } else {
        await apiFetch('/api/v1/alerts/rules', { method: 'POST', idempotent: true, body: JSON.stringify(body) });
        const text = `告警规则「${body.name}」已创建`;
        setMsg(text);
        notify.success('规则已创建', text);
      }
      setDrawerOpen(false);
      await loadAll();
      void onRefreshFleet?.();
    } finally {
      setBusy('');
    }
  };

  const toggleRuleEnabled = async (r: AlertRule) => {
    if (!r.id || busy) return;
    const ruleId = r.id;
    const prevEnabled = !!r.enabled;
    const nextEnabled = !prevEnabled;
    setBusy(`toggle:${ruleId}`);
    setErr('');
    setRules((prev) => prev.map((x) => (x.id === ruleId ? { ...x, enabled: nextEnabled } : x)));
    try {
      const saved = await apiFetch<any>(`/api/v1/alerts/rules/${ruleId}`, {
        method: 'PUT',
        body: JSON.stringify({ ...r, enabled: nextEnabled }),
      });
      const finalEnabled = typeof saved?.enabled === 'boolean' ? saved.enabled : nextEnabled;
      setRules((prev) => prev.map((x) => (x.id === ruleId ? { ...x, enabled: finalEnabled } : x)));
      const text = `已${finalEnabled ? '启用' : '停用'}规则「${r.name}」`;
      setMsg(text);
      notify.success(text);
      if (!finalEnabled) {
        await loadAll();
      }
      void onRefreshFleet?.();
    } catch (ex: any) {
      setRules((prev) => prev.map((x) => (x.id === ruleId ? { ...x, enabled: prevEnabled } : x)));
      setRuleSyncEpoch((prev) => ({ ...prev, [ruleId]: (prev[ruleId] || 0) + 1 }));
      const m = ex.message || '切换规则状态失败';
      setErr(m);
      notify.error('切换失败', m);
    } finally {
      setBusy('');
    }
  };

  const silenceRule = async (r: AlertRule, hours: number) => {
    if (!r.id || busy) return;
    setBusy(`sil:${r.id}`);
    setErr('');
    try {
      const until = hours > 0 ? new Date(Date.now() + hours * 3600 * 1000).toISOString() : null;
      await apiFetch(`/api/v1/alerts/rules/${r.id}`, {
        method: 'PUT',
        body: JSON.stringify({ ...r, silenced_until: until }),
      });
      const text = hours > 0 ? `已将规则「${r.name}」静默 ${hours} 小时` : `已取消规则「${r.name}」的静默`;
      setMsg(text);
      notify.info(text);
      await loadAll();
      void onRefreshFleet?.();
    } catch (ex: any) {
      const m = ex.message || '更新静默状态失败';
      setErr(m);
      notify.error('操作失败', m);
    } finally {
      setBusy('');
    }
  };

  const executeDeleteRule = async (r: AlertRule) => {
    if (!r.id) return;
    setErr('');
    try {
      await apiFetch(`/api/v1/alerts/rules/${r.id}`, { method: 'DELETE' });
      const text = `已删除规则「${r.name}」`;
      setMsg(text);
      notify.success(text);
      await loadAll();
      void onRefreshFleet?.();
    } catch (ex: any) {
      const m = ex.message || '删除规则失败';
      setErr(m);
      notify.error('删除失败', m);
      throw ex;
    }
  };

  const ackIncident = async (id: string) => {
    if (busy) return;
    setBusy(`ack:${id}`);
    setErr('');
    try {
      await apiFetch(`/api/v1/alerts/incidents/${id}/ack`, { method: 'POST', body: JSON.stringify({}) });
      setMsg('已确认该告警事件');
      notify.success('已确认该告警事件');
      await incidents.reload();
      void onRefreshFleet?.();
    } catch (e: any) {
      const m = e.message || '确认告警失败';
      setErr(m);
      notify.error('确认失败', m);
    } finally {
      setBusy('');
    }
  };

  const editChannel = (ch: any) => {
    const c = ch.config || {};
    // O-06：编辑渠道时密码/密钥框一律留空，提交时不覆盖原密钥
    setChForm({
      id: ch.id,
      name: ch.name || '',
      kind: ch.kind || 'telegram',
      enabled: ch.enabled ?? true,
      bot_token: '',
      chat_id: String(c.chat_id || ''),
      proxy_url: c.proxy_url === '***CONFIGURED***' ? '' : String(c.proxy_url || ''),
      mention: channelMention(c),
      webhook_url: c.url === '***CONFIGURED***' ? '' : String(c.url || ''),
      hmac_secret: '',
    });
  };

  const saveChannel = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy('saveCh');
    setErr('');
    setMsg('');
    try {
      const isEdit = !!chForm.id;
      let cfg: Record<string, any>;
      if (chForm.kind === 'telegram') {
        cfg = {
          chat_id: chForm.chat_id.trim(),
          [channelSettings.mention]: chForm.mention.trim(),
        };
        if (chForm.bot_token.trim()) cfg.bot_token = chForm.bot_token.trim();
        if (chForm.proxy_url.trim()) cfg.proxy_url = chForm.proxy_url.trim();
      } else {
        cfg = {};
        if (chForm.webhook_url.trim()) cfg.url = chForm.webhook_url.trim();
        if (chForm.hmac_secret.trim()) cfg.hmac_secret = chForm.hmac_secret.trim();
      }

      if (!isEdit && chForm.kind === 'telegram' && !cfg.bot_token) {
        setErr('新建 Telegram 渠道必须填写 Bot Token');
        setBusy('');
        return;
      }
      if (!isEdit && chForm.kind === channelSettings.webhook.value && !cfg.url) {
        setErr('新建 Webhook 渠道必须填写目标 HTTPS URL');
        setBusy('');
        return;
      }

      const payload = { name: chForm.name.trim(), kind: chForm.kind, enabled: chForm.enabled, config: cfg };
      if (isEdit) {
        await apiFetch(`/api/v1/alerts/channels/${chForm.id}`, { method: 'PUT', body: JSON.stringify(payload) });
        const text = `通知渠道「${payload.name}」已更新（留空密钥已自动保留原值）`;
        setMsg(text);
        notify.success('渠道已更新', text);
      } else {
        await apiFetch('/api/v1/alerts/channels', { method: 'POST', idempotent: true, body: JSON.stringify(payload) });
        const text = `通知渠道「${payload.name}」已创建`;
        setMsg(text);
        notify.success('渠道已创建', text);
      }
      setChForm(emptyChannelForm());
      await loadAll();
    } catch (ex: any) {
      const m = ex.message || '保存通知渠道失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setBusy('');
    }
  };

  const testChannel = async (id: string) => {
    setErr('');
    setMsg('');
    try {
      await apiFetch(`/api/v1/alerts/channels/${id}/test`, { method: 'POST' });
      setMsg('测试告警消息发送成功');
      notify.success('测试告警消息发送成功');
    } catch (e: any) {
      const m = `测试发送失败：${e.message}`;
      setErr(m);
      notify.error('测试发送失败', e.message);
    }
  };

  const executeDeleteChannel = async (ch: any) => {
    setErr('');
    try {
      await apiFetch(`/api/v1/alerts/channels/${ch.id}`, { method: 'DELETE' });
      if (chForm.id === ch.id) setChForm(emptyChannelForm());
      notify.success(`已删除通知渠道「${ch.name}」`);
      await loadAll();
    } catch (ex: any) {
      const m = ex.message || '删除通知渠道失败';
      setErr(m);
      notify.error('删除失败', m);
      throw ex;
    }
  };

  const rulesById = useMemo(() => {
    const m: Record<string, AlertRule> = {};
    for (const r of rules) {
      if (r.id) m[r.id] = r;
    }
    return m;
  }, [rules]);

  const ruleContext = useMemo(() => ({
    hosts: hostOptions, folders,
  }), [
    hostOptions, folders,
  ]);

  const filteredRules = useMemo(() => {
    const q = ruleSearch.trim().toLowerCase();
    return rules.filter((r) => {
      const meta = ALERT_KIND_MAP[r.kind];
      if (ruleGroupFilter !== 'all' && meta?.group !== ruleGroupFilter) {
        return false;
      }
      if (!q) return true;
      const summary = describeAlertRule(r, ruleContext).toLowerCase();
      return (
        (r.name || '').toLowerCase().includes(q) ||
        (r.kind || '').toLowerCase().includes(q) ||
        (meta?.label || '').toLowerCase().includes(q) ||
        summary.includes(q)
      );
    });
  }, [rules, ruleSearch, ruleGroupFilter, ruleContext]);

  const firingCount = page?.firing ?? 0;
  const unackedFiringCount = page?.unacked_firing ?? 0;
  const pageNumber = page?.cursors.length ?? 1;
  const pagination = page && (pageNumber > 1 || page.next_cursor) && (
    <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--hm-muted)]">
      <span className="tabular-nums" aria-live="polite">
        第 {pageNumber} 页 · 本页 {page.items.length} 条 · 共 {page.total} 条
      </span>
      <div className="flex items-center gap-2">
        {[
          { label: '首页', action: () => firstIncidentPage(incFilter), disabled: pageNumber === 1 },
          { label: '上一页', action: incidents.previous, disabled: pageNumber === 1 },
          { label: '下一页', action: incidents.next, disabled: !page.next_cursor },
        ].map(({ label, action, disabled }) => (
          <GlassButton
            key={label}
            size="sm"
            disabled={disabled || incidents.loading || !!busy}
            onClick={async () => {
              await action();
              incidentListRef.current?.scrollIntoView({ block: 'start' });
            }}
          >
            {label}
          </GlassButton>
        ))}
      </div>
    </div>
  );
  const enabledRuleCount = rules.filter((x) => x.enabled).length;
  const silencedRuleCount = rules.filter(
    (r) => r.silenced_until && new Date(r.silenced_until).getTime() > Date.now()
  ).length;

  const highlightTone = (tone?: string): StatusTone => {
    switch (tone) {
      case 'rose':
        return 'error';
      case 'amber':
        return 'warn';
      case 'sky':
        return 'info';
      case 'emerald':
        return 'ok';
      default:
        return 'neutral';
    }
  };

  return (
    <div className="space-y-5">
      {/* 顶栏：全页唯一 1 个刷新按钮 + 响应式分页控件 */}
      <div className="flex flex-col md:flex-row md:flex-wrap md:items-center justify-between gap-3">
        {!embedded && (
          <div className="flex items-center justify-between gap-2">
            <h2 className="text-lg font-semibold text-[var(--hm-text)]">告警通知</h2>
          </div>
        )}
        <div className={`flex items-center gap-2 min-w-0 max-w-full ${embedded ? 'w-full justify-between' : ''}`}>
          <SegmentedControl
            size="md"
            wrap={!isMobile}
            scrollable={isMobile}
            className={isMobile ? 'flex-1 min-w-0' : ''}
            value={tab}
            onChange={(v) => setTab(v as any)}
            options={[
              { value: 'incidents', label: `告警事件 (${page?.firing ?? '—'} 活跃 / ${page?.all_count ?? '—'})` },
              { value: 'rules', label: `告警规则 (${enabledRuleCount} / ${rules.length})` },
              { value: 'channels', label: `通知渠道 (${channels.length})` },
            ]}
          />
          <GlassButton
            size="md"
            onClick={() => void loadAll(true)}
            disabled={refreshing || incidents.loading}
            icon={<RefreshCw className={refreshing ? 'animate-spin' : ''} />}
            iconPosition="start"
            title="刷新告警数据"
            aria-label="刷新告警数据"
          >
            <span className="hidden sm:inline">刷新</span>
          </GlassButton>
        </div>
      </div>

      {/* 顶部 4 格 Liquid Glass KPI 概览卡 */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3 md:gap-4">
        <GlassKpiCard
          band={!page ? 'indigo' : firingCount > 0 ? 'red' : page.pending > 0 ? 'amber' : 'green'}
          onClick={() => {
            setTab('incidents');
            void firstIncidentPage('firing');
          }}
        >
          <div className="flex items-center justify-between text-xs text-[var(--hm-muted)] gap-1">
            <span className="truncate">活跃告警</span>
            <ShieldAlert className={`w-4 h-4 shrink-0 ${firingCount > 0 ? 'text-hm-error' : 'text-hm-ok'}`} />
          </div>
          <div
            className={`mt-2 text-xl md:text-2xl font-bold tabular-nums ${
              firingCount > 0 ? 'text-hm-error' : 'text-hm-ok'
            }`}
          >
            {page?.firing ?? '—'}
          </div>
          <div className="mt-1 text-[11px] text-[var(--hm-muted)] truncate">
            {!page ? '等待事件统计' : page.pending > 0 ? `另有 ${page.pending} 条待触发` : firingCount > 0 ? '正在触发中，点击查看' : '暂无活跃告警'}
          </div>
        </GlassKpiCard>

        <GlassKpiCard
          band={unackedFiringCount > 0 ? 'amber' : 'indigo'}
          onClick={() => {
            setTab('incidents');
            void firstIncidentPage('firing');
          }}
        >
          <div className="flex items-center justify-between text-xs text-[var(--hm-muted)] gap-1">
            <span className="truncate">待确认</span>
            <Clock className={`w-4 h-4 shrink-0 ${unackedFiringCount > 0 ? 'text-hm-warn' : 'text-[var(--hm-muted)]'}`} />
          </div>
          <div
            className={`mt-2 text-xl md:text-2xl font-bold tabular-nums ${
              unackedFiringCount > 0 ? 'text-hm-warn' : 'text-[var(--hm-text)]'
            }`}
          >
            {page?.unacked_firing ?? '—'}
          </div>
          <div className="mt-1 text-[11px] text-[var(--hm-muted)] truncate">
            {!page ? '等待事件统计' : unackedFiringCount > 0 ? '活跃事件等待人工确认' : '无待人工确认事件'}
          </div>
        </GlassKpiCard>

        <GlassKpiCard band="blue" onClick={() => setTab('rules')}>
          <div className="flex items-center justify-between text-xs text-[var(--hm-muted)] gap-1">
            <span className="truncate">已启用规则</span>
            <Bell className="w-4 h-4 text-hm-accent shrink-0" />
          </div>
          <div className="mt-2 flex items-baseline gap-1.5 tabular-nums">
            <span className="text-xl md:text-2xl font-bold text-hm-accent">{enabledRuleCount}</span>
            <span className="text-sm font-normal text-[var(--hm-muted)]">/</span>
            <span className="text-sm font-normal text-[var(--hm-muted)]">{rules.length}</span>
          </div>
          <div className="mt-1 text-[11px] text-[var(--hm-muted)] truncate tabular-nums">
            覆盖 {channels.filter((c) => c.enabled).length} 个活跃通知渠道
          </div>
        </GlassKpiCard>

        <GlassKpiCard band={silencedRuleCount > 0 ? 'amber' : 'green'} onClick={() => setTab('rules')}>
          <div className="flex items-center justify-between text-xs text-[var(--hm-muted)] gap-1">
            <span className="truncate">静默中</span>
            <VolumeX className={`w-4 h-4 shrink-0 ${silencedRuleCount > 0 ? 'text-hm-warn' : 'text-[var(--hm-muted)]'}`} />
          </div>
          <div
            className={`mt-2 text-xl md:text-2xl font-bold tabular-nums ${
              silencedRuleCount > 0 ? 'text-hm-warn' : 'text-[var(--hm-text)]'
            }`}
          >
            {silencedRuleCount}
          </div>
          <div className="mt-1 text-[11px] text-[var(--hm-muted)] truncate">
            {silencedRuleCount > 0 ? '临时静默期满后自动恢复' : '暂无处于静默期的规则'}
          </div>
        </GlassKpiCard>
      </div>

      {msg && (
        <div className="p-3 rounded-[14px] bg-hm-accent/10 border border-hm-accent/26 text-hm-accent text-xs flex justify-between items-center gap-2">
          <span className="min-w-0 break-words">{msg}</span>
          <button type="button" onClick={() => setMsg('')} aria-label="关闭消息" className="hover:opacity-75 shrink-0 p-1">✕</button>
        </div>
      )}
      {err && (
        <div className="p-3 rounded-[14px] bg-hm-negative/10 border border-hm-negative/28 text-hm-error text-xs flex justify-between items-center gap-2">
          <span className="min-w-0 break-words">{err}</span>
          <button type="button" onClick={() => setErr('')} aria-label="关闭错误" className="hover:opacity-75 shrink-0 p-1">✕</button>
        </div>
      )}

      {/* ==================== Tab 1: 告警事件 ==================== */}
      {tab === 'incidents' && (
        <div ref={incidentListRef} className="space-y-3 scroll-mt-[var(--hm-sticky-top)]" aria-busy={incidents.loading}>
          <div className="flex items-center gap-1.5 text-xs mobile:hm-scroll-x mobile:pb-0.5 md:flex-wrap">
            {([
              { id: 'all', label: `全部 (${page?.all_count ?? '—'})` },
              { id: 'firing', label: `活跃 / 待触发 (${page ? page.firing + page.pending : '—'})` },
              { id: 'resolved', label: `已恢复 / 已通知 (${page?.resolved ?? '—'})` },
            ] as const).map((f) => (
              <button
                type="button"
                key={f.id}
                aria-pressed={incFilter === f.id}
                onClick={() => void firstIncidentPage(f.id)}
                className={`hm-pill-btn px-3 py-1 mobile:min-h-8 text-xs snap-start tabular-nums ${
                  incFilter === f.id ? 'hm-pill-btn-active' : ''
                }`}
              >
                {f.label}
              </button>
            ))}
          </div>

          {incidents.error && (
            <div role="alert" className="hm-card p-3 text-xs text-hm-error">
              {incidents.error}{page && ' · 显示上次成功加载的数据'}
            </div>
          )}
          {incidents.loading && <div role="status" className="text-xs text-[var(--hm-muted)]">正在加载告警事件…</div>}
          {pagination}
          {!page ? null : page.items.length === 0 ? (
            <div className="hm-card p-10 md:p-14 text-center space-y-3">
              <div className="w-12 h-12 rounded-2xl bg-hm-positive/12 border border-hm-positive/26 flex items-center justify-center mx-auto">
                <CheckCircle2 className="w-6 h-6 text-hm-ok" />
              </div>
              <div className="space-y-1">
                <div className="text-sm font-semibold text-[var(--hm-text)]">
                  {pageNumber > 1 ? '本页事件已变更，请返回上一页' : incFilter === 'firing'
                    ? '当前没有活跃或待触发告警'
                    : incFilter === 'resolved'
                      ? '暂无已恢复或一次性通知事件'
                      : '暂无任何告警事件记录'}
                </div>
                {enabledRuleCount === 0 && (
                  <p className="text-xs text-[var(--hm-muted)]">尚未启用告警规则</p>
                )}
              </div>
              <div className="flex flex-wrap items-center justify-center gap-2 pt-1">
                {incFilter !== 'all' && page.all_count > 0 && (
                  <GlassButton size="sm" onClick={() => void firstIncidentPage('all')}>
                    查看全部事件 ({page.all_count})
                  </GlassButton>
                )}
                <GlassButton
                  size="sm"
                  material="tinted"
                  onClick={() => setTab('rules')}
                  className="hm-primary"
                >
                  管理告警规则
                </GlassButton>
              </div>
            </div>
          ) : (
            page.items.map((inc) => {
              const isFiring = inc.state === 'firing';
              const isNotified = inc.state === 'notified';
              const stateBadge = incidentStateMeta(inc.state);
              const highlights = parseIncidentHighlights(inc.context_json);
              const linkedRule = inc.rule_id ? rulesById[inc.rule_id] : undefined;
              const linkedSilenced = linkedRule?.silenced_until && new Date(linkedRule.silenced_until).getTime() > Date.now();
              const hasActions =
                (isFiring && !inc.ack_by) ||
                (linkedRule && !linkedSilenced && (isFiring || isNotified));
              return (
                <div
                  key={inc.id}
                  className={`hm-card hm-card-interactive hm-cv-item p-4 flex flex-col md:flex-row md:flex-wrap items-stretch md:items-start justify-between gap-3 ${
                    isFiring ? '!border-hm-negative/45 bg-none bg-hm-negative/[0.05]' : ''
                  }`}
                >
                  <div className="space-y-2 min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      {isNotified ? (
                        <Info className="w-4 h-4 text-hm-accent shrink-0" />
                      ) : (
                        <ShieldAlert className={`w-4 h-4 shrink-0 ${isFiring ? 'text-hm-error animate-pulse' : 'text-hm-ok'}`} />
                      )}
                      <span className="font-semibold text-sm text-[var(--hm-text)] break-words">{inc.rule_name}</span>
                      <StatusPill tone={stateBadge.tone} dot pulse={stateBadge.pulse}>
                        {stateBadge.label} · v{inc.version}
                      </StatusPill>
                      {(inc.host_name || inc.host_id) && (
                        <span className="text-[11px] font-mono text-hm-accent whitespace-nowrap">
                          {inc.host_name || inc.host_id}
                        </span>
                      )}
                      {inc.ack_by && (
                        <StatusPill tone="violet" className="text-[10px]">
                          已确认: {inc.ack_by} ({fmtTime(inc.ack_at)})
                        </StatusPill>
                      )}
                    </div>
                    <p className="text-xs text-[var(--hm-muted)] break-words leading-relaxed">{inc.summary}</p>
                    {highlights.length > 0 && (
                      <div className="flex flex-wrap gap-1.5 pt-0.5">
                        {highlights.map((h, i) => (
                          <StatusPill key={i} tone={highlightTone(h.tone)} className="font-mono text-[10px] px-2 py-0">
                            {h.label}
                          </StatusPill>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="flex flex-col md:items-end gap-2 shrink-0">
                    <div className="text-[11px] text-[var(--hm-muted)] font-mono md:text-right flex flex-wrap md:block gap-x-3 gap-y-0.5 tabular-nums">
                      <div>触发：{fmtTime(inc.started_at)}</div>
                      {inc.resolved_at && <div className="text-hm-ok">恢复：{fmtTime(inc.resolved_at)}</div>}
                    </div>
                    {hasActions && (
                      <div className="flex items-center gap-2 mobile:w-full pt-1 md:pt-0">
                        {isFiring && !inc.ack_by && (
                          <button
                            type="button"
                            onClick={() => ackIncident(inc.id)}
                            disabled={busy === `ack:${inc.id}`}
                            className="hm-pill-btn h-7 mobile:min-h-[40px] mobile:flex-1 px-2.5 text-xs bg-hm-positive/16 border-hm-positive/32 text-hm-ok"
                          >
                            <Check className="w-3.5 h-3.5 shrink-0" /> 确认告警
                          </button>
                        )}
                        {linkedRule && !linkedSilenced && (isFiring || isNotified) && (
                          <button
                            type="button"
                            onClick={() => silenceRule(linkedRule, 1)}
                            disabled={busy === `sil:${linkedRule.id}`}
                            className="hm-pill-btn h-7 mobile:min-h-[40px] mobile:flex-1 px-2.5 text-[11px] mobile:text-xs hover:text-hm-warn"
                            title="将对应规则临时静默 1 小时"
                          >
                            <VolumeX className="w-3.5 h-3.5 shrink-0" /> 静默 1h
                          </button>
                        )}
                      </div>
                    )}
                  </div>
                </div>
              );
            })
          )}
          {page && page.items.length > 5 && pagination}
        </div>
      )}

      {/* ==================== Tab 2: 告警规则（宽敞主列表 + 右侧抽屉） ==================== */}
      {tab === 'rules' && (
        <div className="space-y-4">
          {/* 顶部工具栏 */}
          <div className="hm-card p-4 space-y-3.5">
            <div className="flex flex-col md:flex-row md:flex-wrap md:items-center justify-between gap-3">
              <div className="flex flex-col md:flex-row md:flex-wrap md:items-center gap-2 flex-1 min-w-0">
                <GlassInput
                  size="sm"
                  value={ruleSearch}
                  onValueChange={setRuleSearch}
                  start={<Search />}
                  clearLabel="清空"
                  placeholder="搜索规则名称、指标或条件..."
                  aria-label="搜索告警规则"
                  className="w-full md:w-64"
                />
                <SegmentedControl
                  size="sm"
                  wrap={!isMobile}
                  scrollable={isMobile}
                  className={isMobile ? 'w-full' : ''}
                  value={ruleGroupFilter}
                  onChange={(v) => setRuleGroupFilter(v as any)}
                  options={[
                    { value: 'all', label: '全部类型' },
                    // hm:if network
                    { value: '网络质量与路由', label: '网络与路由' },
                    // hm:end
                    { value: '主机资源与在线', label: '主机与资源' },
                    OPERATIONS_GROUP,
                  ]}
                />
              </div>

              <GlassButton
                size="sm"
                material="tinted"
                onClick={openCreateDrawer}
                icon={<Plus />}
                iconPosition="start"
                className="hm-primary mobile:w-full"
              >
                新建告警规则
              </GlassButton>
            </div>

            {/* 一键常用场景模板 */}
            <div className="pt-3 border-t border-[var(--hm-border)] space-y-2">
              <div className="flex items-center gap-1.5 text-[11px] text-[var(--hm-muted)]">
                <Sparkles className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                <span>场景模板</span>
              </div>
              <div className="flex gap-1.5 mobile:hm-scroll-x mobile:pb-0.5 md:flex-wrap">
                {ALERT_RULE_PRESETS.map((preset) => (
                  <button
                    key={preset.id}
                    type="button"
                    onClick={() => openPresetDrawer(preset)}
                    title={preset.description}
                    className="hm-pill-btn px-2.5 py-1 mobile:min-h-8 text-xs snap-start"
                  >
                    <span className="text-[var(--hm-text)] font-medium">{preset.label}</span>
                    <StatusPill tone="info" className="text-[10px] py-0 px-1.5">
                      {preset.tag}
                    </StatusPill>
                  </button>
                ))}
              </div>
            </div>
          </div>

          {/* 宽敞规则卡片列表 */}
          {filteredRules.length === 0 ? (
            <div className="hm-card p-10 text-center text-xs text-[var(--hm-muted)] space-y-2">
              <Bell className="w-8 h-8 text-[var(--hm-muted)] mx-auto" />
              <div>{rules.length === 0 ? '还没有配置告警规则，点击上方「新建告警规则」或场景模板快速开始' : '没有匹配当前搜索条件的规则'}</div>
            </div>
          ) : (
            <div className="space-y-2.5">
              {filteredRules.map((r) => {
                const silenced = r.silenced_until && new Date(r.silenced_until).getTime() > Date.now();
                const meta = ALERT_KIND_MAP[r.kind];
                const summary = describeAlertRule(r, ruleContext);
                const isToggling = busy === `toggle:${r.id}`;
                const silenceMenuOpen = openSilenceRuleId === r.id;
                return (
                  <div
                    key={r.id}
                    className={`hm-card hm-card-interactive p-4 flex flex-wrap items-center justify-between gap-3 md:gap-4 text-xs transition-[transform,border-color,box-shadow] relative ${
                      silenceMenuOpen ? 'z-20' : 'hm-cv-item'
                    } ${!r.enabled ? 'opacity-65' : ''}`}
                  >
                    <div className="flex items-start gap-3 md:gap-3.5 min-w-0 flex-1">
                      {/* 一键启停开关（Liquid Glass Switch） */}
                      <div className="pt-0.5 shrink-0" title={r.enabled ? '点击停用规则' : '点击启用规则'}>
                        <Switch
                          size="sm"
                          label=""
                          aria-label={`启用告警规则「${r.name}」`}
                          syncEpoch={r.id ? ruleSyncEpoch[r.id] || 0 : 0}
                          checked={!!r.enabled}
                          disabled={isToggling || Boolean(busy)}
                          onChange={() => void toggleRuleEnabled(r)}
                        />
                      </div>

                      <div className="min-w-0 flex-1 space-y-1.5">
                        <div className="flex flex-wrap items-center gap-1.5 md:gap-2">
                          <button
                            type="button"
                            onClick={() => openEditDrawer(r)}
                            className="font-semibold text-sm text-[var(--hm-text)] hover:text-hm-accent transition text-left whitespace-normal break-words"
                          >
                            {r.name}
                          </button>
                          <StatusPill tone="neutral" className="text-[10px]">
                            {meta?.shortLabel || r.kind}
                          </StatusPill>
                          <StatusPill
                            tone={r.severity === 'critical' ? 'error' : r.severity === 'info' ? 'info' : 'warn'}
                            className="text-[10px]"
                          >
                            {r.severity === 'critical' ? '严重' : r.severity === 'info' ? '提示' : '警告'}
                          </StatusPill>
                          {r.quiet_hours?.enabled && (
                            <StatusPill tone="violet" className="text-[10px] font-mono">
                              <Moon className="w-2.5 h-2.5 shrink-0" /> {r.quiet_hours.start}-{r.quiet_hours.end}
                            </StatusPill>
                          )}
                          {silenced && (
                            <StatusPill tone="warn" className="text-[10px] font-mono">
                              <VolumeX className="w-3 h-3 shrink-0" /> 静默至 {fmtTime(r.silenced_until!)}
                            </StatusPill>
                          )}
                        </div>
                        <div className="text-[var(--hm-muted)] leading-relaxed break-words">{summary}</div>
                      </div>

                      {/* 移动端右侧 ⋯ 菜单按钮 */}
                      <div className="md:hidden shrink-0">
                        <button
                          type="button"
                          onClick={() => setRuleActionTarget(r)}
                          aria-label={`更多操作：${r.name}`}
                          className="hm-icon-btn -mr-2 -mt-1.5 rounded-full text-[var(--hm-muted)] active:bg-[var(--hm-surface-3)]"
                        >
                          <MoreHorizontal className="w-4 h-4" />
                        </button>
                      </div>
                    </div>

                    {/* PC 端精简 4 项操作按钮（列表项内使用 .hm-pill-btn） */}
                    <div className="hidden md:flex items-center gap-1.5 shrink-0">
                      {silenced ? (
                        <button
                          type="button"
                          onClick={() => silenceRule(r, 0)}
                          disabled={busy === `sil:${r.id}`}
                          className="hm-pill-btn h-7 px-2.5 text-[11px] bg-hm-caution/16 border-hm-caution/32 text-hm-warn"
                        >
                          <VolumeX className="w-3 h-3 shrink-0" />
                          <span>解除静默</span>
                        </button>
                      ) : (
                        <div className="relative" data-silence-menu-root={r.id || ''}>
                          <button
                            type="button"
                            disabled={busy === `sil:${r.id}`}
                            aria-haspopup="menu"
                            aria-expanded={silenceMenuOpen}
                            onClick={() =>
                              setOpenSilenceRuleId((prev) => (prev === r.id ? null : r.id || null))
                            }
                            className={`hm-pill-btn h-7 px-2.5 text-[11px] ${
                              silenceMenuOpen
                                ? '!border-hm-caution/45 !bg-hm-caution/14 !text-hm-warn'
                                : 'hover:text-hm-warn'
                            }`}
                          >
                            <VolumeX className="w-3 h-3 shrink-0" />
                            <span>静默</span>
                            <ChevronDown className="w-3 h-3 shrink-0 opacity-75" />
                          </button>

                          {silenceMenuOpen && (
                            <div
                              role="menu"
                              className="absolute right-0 top-full mt-1.5 w-32 z-30 rounded-[14px] bg-[var(--hm-surface-elevated)] backdrop-blur-xl border border-[var(--hm-border)] shadow-[var(--hm-shadow-float)] p-1 space-y-0.5 text-xs"
                            >
                              {[
                                { hours: 1, label: '静默 1 小时' },
                                { hours: 4, label: '静默 4 小时' },
                                { hours: 24, label: '静默 24 小时' },
                              ].map((opt) => (
                                <button
                                  key={opt.hours}
                                  type="button"
                                  role="menuitem"
                                  onClick={() => {
                                    setOpenSilenceRuleId(null);
                                    silenceRule(r, opt.hours);
                                  }}
                                  className="w-full px-2.5 py-1.5 rounded-[10px] text-left text-[var(--hm-text)] hover:bg-hm-caution/14 hover:text-hm-warn transition"
                                >
                                  {opt.label}
                                </button>
                              ))}
                            </div>
                          )}
                        </div>
                      )}
                      <button
                        type="button"
                        onClick={() => openCopyDrawer(r)}
                        className="hm-pill-btn h-7 w-7 p-0 text-[var(--hm-muted)] hover:text-hm-accent"
                        title="复制为新规则"
                        aria-label="复制规则"
                      >
                        <Copy className="w-3.5 h-3.5" />
                      </button>
                      <button
                        type="button"
                        onClick={() => openEditDrawer(r)}
                        className="hm-pill-btn h-7 w-7 p-0 text-[var(--hm-muted)] hover:text-hm-accent"
                        title="编辑规则"
                        aria-label="编辑规则"
                      >
                        <Pencil className="w-3.5 h-3.5" />
                      </button>
                      <button
                        type="button"
                        onClick={() => setDeleteRuleTarget(r)}
                        className="hm-pill-btn h-7 w-7 p-0 text-[var(--hm-muted)] hover:text-hm-error hover:bg-hm-negative/10 hover:border-hm-negative/30"
                        title="删除规则"
                        aria-label="删除规则"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      )}

      {/* ==================== Tab 3: 通知渠道 ==================== */}
      {tab === 'channels' && (
        <div className="grid grid-cols-1 lg:grid-cols-3 gap-4">
          <form onSubmit={saveChannel} className="hm-card p-4 space-y-3 text-xs h-fit">
            <div className="flex items-center justify-between">
              <h3 className="font-semibold text-sm text-[var(--hm-text)]">
                {chForm.id ? '编辑通知渠道' : '新增告警通知渠道'}
              </h3>
              {chForm.id && (
                <button
                  type="button"
                  onClick={() => setChForm(emptyChannelForm())}
                  className="text-[var(--hm-muted)] hover:text-[var(--hm-text)] transition"
                >
                  取消编辑
                </button>
              )}
            </div>
            <div>
              <label htmlFor="hm-ch-name" className="block text-[var(--hm-muted)] mb-1">渠道名称 *</label>
              <input
                id="hm-ch-name"
                required
                value={chForm.name}
                onChange={(e) => setChForm({ ...chForm, name: e.target.value })}
                placeholder="如 Telegram 运维群或告警中心"
                className="hm-input w-full h-10 px-3 text-xs"
              />
            </div>
            <div>
              <label className="block text-[var(--hm-muted)] mb-1">渠道类型</label>
              <SelectDropdown
                size="md"
                className="w-full"
                sheetTitle="选择通知渠道类型"
                value={chForm.kind}
                disabled={!!chForm.id}
                onChange={(v) => setChForm({ ...chForm, kind: v })}
                options={[
                  { value: 'telegram', label: 'Telegram Bot（支持代理与 @提及）' },
                  channelSettings.webhook,
                ]}
              />
            </div>
            {chForm.kind === 'telegram' ? (
              <>
                <div>
                  <label htmlFor="hm-ch-bot-token" className="block text-[var(--hm-muted)] mb-1">
                    Telegram Bot Token {chForm.id ? '（留空保持原密钥不变）' : '*'}
                  </label>
                  <input
                    id="hm-ch-bot-token"
                    type="password"
                    required={!chForm.id}
                    value={chForm.bot_token}
                    onChange={(e) => setChForm({ ...chForm, bot_token: e.target.value })}
                    placeholder={chForm.id ? '留空保持原密钥不变' : '123456:ABC-DEF...'}
                    className="hm-input w-full h-10 px-3 font-mono text-xs"
                  />
                </div>
                <div>
                  <label htmlFor="hm-ch-chat-id" className="block text-[var(--hm-muted)] mb-1">Chat ID *</label>
                  <input
                    id="hm-ch-chat-id"
                    required
                    value={chForm.chat_id}
                    onChange={(e) => setChForm({ ...chForm, chat_id: e.target.value })}
                    placeholder="如 -1001234567890"
                    className="hm-input w-full h-10 px-3 font-mono text-xs"
                  />
                </div>
                <div>
                  <label htmlFor="hm-ch-mention" className="block text-[var(--hm-muted)] mb-1">{channelSettings.mentionLabel}</label>
                  <input
                    id="hm-ch-mention"
                    value={chForm.mention}
                    onChange={(e) => setChForm({ ...chForm, mention: e.target.value })}
                    placeholder="如 @oncall"
                    className="hm-input w-full h-10 px-3 font-mono text-xs"
                  />
                </div>
                <div>
                  <label htmlFor="hm-ch-proxy-url" className="block text-[var(--hm-muted)] mb-1">HTTP / SOCKS 代理地址（可选）</label>
                  <input
                    id="hm-ch-proxy-url"
                    type="url"
                    value={chForm.proxy_url}
                    onChange={(e) => setChForm({ ...chForm, proxy_url: e.target.value })}
                    placeholder="如 http://127.0.0.1:7890"
                    className="hm-input w-full h-10 px-3 font-mono text-xs"
                  />
                </div>
              </>
            ) : (
              <>
                <div>
                  <label htmlFor="hm-ch-webhook-url" className="block text-[var(--hm-muted)] mb-1">
                    Webhook 目标 URL {chForm.id ? '（留空保持原地址不变）' : '*'}
                  </label>
                  <input
                    id="hm-ch-webhook-url"
                    type="url"
                    required={!chForm.id}
                    value={chForm.webhook_url}
                    onChange={(e) => setChForm({ ...chForm, webhook_url: e.target.value })}
                    placeholder="https://alerts.example.com/hostmoon/hook"
                    className="hm-input w-full h-10 px-3 font-mono text-xs"
                  />
                </div>
                <div>
                  <label htmlFor="hm-ch-hmac-secret" className="block text-[var(--hm-muted)] mb-1">
                    HMAC-SHA256 签名密钥{chForm.id ? '（留空保持原密钥不变）' : '（可选）'}
                  </label>
                  <input
                    id="hm-ch-hmac-secret"
                    type="password"
                    value={chForm.hmac_secret}
                    onChange={(e) => setChForm({ ...chForm, hmac_secret: e.target.value })}
                    placeholder={chForm.id ? '留空保持原密钥不变' : '用于校验请求签名（可选）'}
                    className="hm-input w-full h-10 px-3 font-mono text-xs"
                  />
                </div>
              </>
            )}
            <div className="flex items-center justify-between gap-2 text-[var(--hm-text)] min-h-9 pt-1">
              <span>启用渠道投递</span>
              <Switch
                size="sm"
                label=""
                aria-label="启用渠道投递"
                checked={!!chForm.enabled}
                onChange={(checked) => setChForm({ ...chForm, enabled: checked })}
              />
            </div>
            <GlassButton
              type="submit"
              size="md"
              material="tinted"
              disabled={busy === 'saveCh'}
              className="w-full hm-primary"
            >
              {chForm.id ? '保存渠道修改' : '保存渠道'}
            </GlassButton>
          </form>

          <div className="lg:col-span-2 space-y-3">
            {channels.map((ch) => (
              <div
                key={ch.id}
                className="hm-card hm-cv-item p-4 flex flex-col sm:flex-row sm:items-center justify-between gap-3 text-xs"
              >
                <div className="flex items-center gap-3 min-w-0 flex-1">
                  {ch.kind === 'telegram' ? (
                    <Send className="w-4 h-4 text-hm-accent shrink-0" />
                  ) : (
                    <Webhook className="w-4 h-4 text-hm-violet shrink-0" />
                  )}
                  <div className="min-w-0 flex-1">
                    <div className="font-semibold text-sm text-[var(--hm-text)] flex flex-wrap items-center gap-2">
                      <span className="truncate">{ch.name}</span>
                      {!ch.enabled && (
                        <StatusPill tone="neutral" className="text-[10px]">
                          已禁用
                        </StatusPill>
                      )}
                    </div>
                    <div className="text-[var(--hm-muted)] font-mono text-[11px] break-all sm:truncate">
                      {ch.kind} ·{' '}
                      {ch.kind === 'telegram'
                        ? [`chat_id=${ch.config?.chat_id || ''}`, channelMention(ch.config)].filter(Boolean).join(' · ')
                        : ch.config?.url || ''}
                    </div>
                    {ch.backlog && (
                      <div className="mt-1 text-[11px] text-[var(--hm-muted)]">
                        待投递 {ch.backlog.count} 条 · 最早入队 {fmtTime(ch.backlog.oldest_at)}
                        {ch.backlog.next_retry_ms > 0 && <span> · 下次重试 {fmtTime(ch.backlog.next_retry_ms)}</span>}
                      </div>
                    )}
                  </div>
                </div>
                <div className="flex items-center gap-2 shrink-0 sm:w-auto w-full pt-2 sm:pt-0 border-t sm:border-t-0 border-[var(--hm-border)]">
                  <button
                    type="button"
                    onClick={() => testChannel(ch.id)}
                    className="hm-pill-btn hm-pill-btn-active h-8 mobile:min-h-10 mobile:flex-1 px-3 text-xs"
                  >
                    发送测试
                  </button>
                  <button
                    type="button"
                    onClick={() => editChannel(ch)}
                    className="hm-pill-btn h-8 w-8 p-0 mobile:min-h-10 mobile:min-w-10 text-[var(--hm-muted)] hover:text-hm-accent"
                    title="编辑渠道"
                    aria-label="编辑渠道"
                  >
                    <Pencil className="w-3.5 h-3.5" />
                  </button>
                  <button
                    type="button"
                    onClick={() => setDeleteChannelTarget(ch)}
                    className="hm-pill-btn h-8 w-8 p-0 mobile:min-h-10 mobile:min-w-10 text-[var(--hm-muted)] hover:text-hm-error hover:bg-hm-negative/10 hover:border-hm-negative/30"
                    title="删除渠道"
                    aria-label="删除渠道"
                  >
                    <Trash2 className="w-4 h-4" />
                  </button>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* 移动端规则 ⋯ 操作菜单 Sheet */}
      <Sheet
        open={!!ruleActionTarget}
        onClose={() => setRuleActionTarget(null)}
        title={ruleActionTarget?.name || '规则操作'}
        subtitle={ruleActionTarget ? ALERT_KIND_MAP[ruleActionTarget.kind]?.label || ruleActionTarget.kind : undefined}
        variant="auto"
        desktop="none"
      >
        {ruleActionTarget && (() => {
          const r = ruleActionTarget;
          const silenced = r.silenced_until && new Date(r.silenced_until).getTime() > Date.now();
          return (
            <div className="space-y-2 text-sm">
              <button
                type="button"
                onClick={() => {
                  setRuleActionTarget(null);
                  openEditDrawer(r);
                }}
                className="w-full min-h-[48px] px-3.5 rounded-xl bg-[var(--hm-surface-2)] border border-[var(--hm-border)] text-[var(--hm-text)] flex items-center gap-3 text-left"
              >
                <Pencil className="w-4 h-4 text-hm-accent shrink-0" />
                <span>编辑告警规则</span>
              </button>
              <button
                type="button"
                onClick={() => {
                  setRuleActionTarget(null);
                  openCopyDrawer(r);
                }}
                className="w-full min-h-[48px] px-3.5 rounded-xl bg-[var(--hm-surface-2)] border border-[var(--hm-border)] text-[var(--hm-text)] flex items-center gap-3 text-left"
              >
                <Copy className="w-4 h-4 text-hm-accent shrink-0" />
                <span>复制为新规则</span>
              </button>
              {silenced ? (
                <button
                  type="button"
                  disabled={busy === `sil:${r.id}`}
                  onClick={() => {
                    setRuleActionTarget(null);
                    silenceRule(r, 0);
                  }}
                  className="w-full min-h-[48px] px-3.5 rounded-xl bg-hm-caution/14 border border-hm-caution/32 text-hm-warn flex items-center gap-3 text-left"
                >
                  <VolumeX className="w-4 h-4 shrink-0" />
                  <span>解除静默</span>
                </button>
              ) : (
                <div className="p-3 rounded-xl bg-[var(--hm-surface-2)] border border-[var(--hm-border)] space-y-2">
                  <div className="text-xs text-[var(--hm-muted)] flex items-center gap-1.5">
                    <VolumeX className="w-3.5 h-3.5 text-hm-warn" />
                    <span>临时静默该规则</span>
                  </div>
                  <div className="grid grid-cols-3 gap-2">
                    {[1, 4, 24].map((h) => (
                      <button
                        key={h}
                        type="button"
                        disabled={busy === `sil:${r.id}`}
                        onClick={() => {
                          setRuleActionTarget(null);
                          silenceRule(r, h);
                        }}
                        className="hm-pill-btn min-h-[44px] px-3 py-2 text-xs font-medium"
                      >
                        静默 {h}h
                      </button>
                    ))}
                  </div>
                </div>
              )}
              <button
                type="button"
                onClick={() => {
                  setRuleActionTarget(null);
                  setDeleteRuleTarget(r);
                }}
                className="w-full min-h-[48px] px-3.5 rounded-xl bg-hm-negative/10 border border-hm-negative/28 text-hm-error flex items-center gap-3 text-left"
              >
                <Trash2 className="w-4 h-4 shrink-0" />
                <span>删除告警规则</span>
              </button>
            </div>
          );
        })()}
      </Sheet>

      {/* 删除规则 / 渠道 Liquid Glass 确认弹窗 */}
      <ConfirmGlassDialog
        open={!!deleteRuleTarget}
        onOpenChange={(open) => {
          if (!open) setDeleteRuleTarget(null);
        }}
        title="删除告警规则"
        description={deleteRuleTarget ? `确定删除告警规则「${deleteRuleTarget.name}」？删除后将立即停止该规则的实时评估。` : ''}
        confirmLabel="删除规则"
        cancelLabel="取消"
        confirmVariant="solid"
        icon={<Trash2 className="w-5 h-5 text-hm-error" />}
        onConfirm={async () => {
          if (deleteRuleTarget) {
            await executeDeleteRule(deleteRuleTarget);
            setDeleteRuleTarget(null);
          }
        }}
      />

      <ConfirmGlassDialog
        open={!!deleteChannelTarget}
        onOpenChange={(open) => {
          if (!open) setDeleteChannelTarget(null);
        }}
        title="删除通知渠道"
        description={deleteChannelTarget ? `确定删除通知渠道「${deleteChannelTarget.name}」？删除后依赖此渠道的规则将不再向其投递。` : ''}
        confirmLabel="删除渠道"
        cancelLabel="取消"
        confirmVariant="solid"
        icon={<Trash2 className="w-5 h-5 text-hm-error" />}
        onConfirm={async () => {
          if (deleteChannelTarget) {
            await executeDeleteChannel(deleteChannelTarget);
            setDeleteChannelTarget(null);
          }
        }}
      />

      {/* 右侧规则配置抽屉 / 移动全屏 Sheet */}
      <AlertRuleDrawer
        open={drawerOpen}
        initialForm={drawerInitial}
        hosts={hostOptions}
        folders={folders}
        channels={channels}
        saving={busy === 'saveRule'}
        onClose={() => setDrawerOpen(false)}
        onSave={saveRuleFromDrawer}
      />
    </div>
  );
};
