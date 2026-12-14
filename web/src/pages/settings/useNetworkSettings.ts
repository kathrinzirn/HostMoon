import { useCallback, useEffect, useState } from 'react';
import { apiFetch, REVALIDATE } from '../../api';
import { notify } from '../../components/ui/GlassSurface';
import { pickDefaultSource } from '../../utils/continents';
import { VIEW_PREF_KEYS, writePrefString } from '../../utils/viewPrefs';
import type { DangerConfirmState } from '../SettingsPage';

type AnomalySensitivityLevel = 'high' | 'medium' | 'low';

const normalizeAnomalySensitivity = (raw?: string): AnomalySensitivityLevel => {
  const v = String(raw || '').trim().toLowerCase();
  if (v === 'high' || v === 'low' || v === 'medium') return v;
  return 'medium';
};

const ANOMALY_SENSITIVITY_META: Record<
  AnomalySensitivityLevel,
  {
    label: string;
    pill: string;
    tone: 'warn' | 'ok' | 'info';
    desc: string;
    metrics: string;
  }
> = {
  high: {
    label: '高灵敏',
    pill: '高灵敏 · 原严格阈值',
    tone: 'warn',
    desc: '沿用原有严格阈值，适合需要第一时间感知轻微波动与短暂间歇丢包的场景。',
    metrics: '降级丢包 ≥5.5%（≥2 轮） · 延迟 ≥1.45× / +25ms · 连续 3 轮全超时判中断 · 持续确认按规则默认（2 分钟）',
  },
  medium: {
    label: '中档',
    pill: '中档 · 默认推荐',
    tone: 'ok',
    desc: '在检出速度与降噪之间取得平衡，要求近 2 轮仍存在丢包，过滤短暂间歇超时与刚恢复的滑窗拖尾。',
    metrics: '降级丢包 ≥8.5%（≥3 轮，需近 2 轮仍有丢包） · 延迟 ≥1.65× / +38ms · 连续 4 轮全超时判中断 · 持续确认 ≥4 分钟',
  },
  low: {
    label: '低灵敏',
    pill: '低灵敏 · 稳健',
    tone: 'info',
    desc: '仅对显著且持续的延迟升高、高比例丢包或明确链路中断触发降级提示与告警。',
    metrics: '降级丢包 ≥13%（≥4 轮，需近 2 轮仍有丢包） · 延迟 ≥1.90× / +55ms · 连续 5 轮全超时判中断 · 持续确认 ≥6 分钟',
  },
};

export function useNetworkSettings(
  active: boolean,
  hosts: any[],
  setErr: (value: string) => void,
  setMsg: (value: string) => void,
  setConfirmSheet: (value: DangerConfirmState) => void,
) {
  // 中国四网 ICMP 探测全局开关（默认关闭：关闭时后端与节点不再请求中国四网 ICMP）
  const [chinaISPICMPEnabled, setChinaISPICMPEnabled] = useState(false);
  const [chinaISPICMPBusy, setChinaISPICMPBusy] = useState(false);
  const [chinaISPICMPSyncEpoch, setChinaISPICMPSyncEpoch] = useState(0);
  const [chinaISPICMPUpdatedAt, setChinaISPICMPUpdatedAt] = useState('');

  // 网络异常关注范围开关（默认开启：仅对电信/联通/移动 Direct/Premium 线路做突发异常检测与提示）
  const [anomalyPremiumOnly, setAnomalyPremiumOnly] = useState(true);
  const [anomalyPremiumBusy, setAnomalyPremiumBusy] = useState(false);
  const [anomalyPremiumSyncEpoch, setAnomalyPremiumSyncEpoch] = useState(0);

  // 网络降级研判灵敏度 3 档（high=高灵敏 / medium=中档[默认] / low=低灵敏）
  const [anomalySensitivity, setAnomalySensitivity] = useState<AnomalySensitivityLevel>('medium');
  const [anomalySensitivityBusy, setAnomalySensitivityBusy] = useState(false);

  // 平台级默认观测源（空串表示自动优先 PEK 非内网观测节点）
  const [defaultSourceHostId, setDefaultSourceHostId] = useState<string>('');
  const [defaultSourceBusy, setDefaultSourceBusy] = useState(false);

  // 中国四网 NextTrace 路由追踪采集策略、API v4 配置与节点安装状态
  const [traceCfg, setTraceCfg] = useState<any>({
    enabled: true,
    interval_hours: 24,
    cron_expr: '',
    timezone: 'Asia/Shanghai',
    mode: 'tcp',
    max_hops: 24,
    queries: 3,
    keep_days: 90,
    api_v4_token_configured: false,
    api_v4_token_hint: '',
  });
  const [traceFreqPreset, setTraceFreqPreset] = useState<string>('24');
  const [traceBusy, setTraceBusy] = useState(false);
  const [traceV4TokenDraft, setTraceV4TokenDraft] = useState('');
  const [showTraceV4Token, setShowTraceV4Token] = useState(false);
  const [traceV4Testing, setTraceV4Testing] = useState(false);
  const [traceV4TestRes, setTraceV4TestRes] = useState<{
    ok: boolean;
    status_code?: number;
    latency_ms?: number;
    remaining?: string;
    expires_at?: string;
    quota_source?: string;
    sample_location?: string;
    message?: string;
  } | null>(null);
  const [traceNodeStatuses, setTraceNodeStatuses] = useState<Array<{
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
  }>>([]);
  const [traceNodesLoading, setTraceNodesLoading] = useState(false);
  const [traceNodesCheckedOnce, setTraceNodesCheckedOnce] = useState(false);

  const load = useCallback(async () => {
    const [trace, probe] = await Promise.allSettled([
      apiFetch<any>('/api/v1/settings/net-trace'),
      apiFetch<{
        china_isp_icmp_enabled?: boolean;
        anomaly_premium_three_isp_only?: boolean;
        anomaly_sensitivity?: string;
        default_source_host_id?: string;
        updated_at?: string;
      }>('/api/v1/settings/network-probe'),
    ]);
    if (trace.status === 'fulfilled' && trace.value) {
      const tc = trace.value;
      setTraceCfg(tc);
      if (tc.cron_expr) {
        setTraceFreqPreset('cron');
      } else if ([6, 12, 24, 72, 168].includes(Number(tc.interval_hours))) {
        setTraceFreqPreset(String(tc.interval_hours));
      } else {
        setTraceFreqPreset('custom_hours');
      }
    }
    if (probe.status === 'fulfilled' && probe.value) {
      const np = probe.value;
      setChinaISPICMPEnabled(Boolean(np.china_isp_icmp_enabled));
      setAnomalyPremiumOnly(np.anomaly_premium_three_isp_only !== false);
      setAnomalySensitivity(normalizeAnomalySensitivity(np.anomaly_sensitivity));
      setDefaultSourceHostId(String(np.default_source_host_id || '').trim());
      setChinaISPICMPUpdatedAt(np.updated_at || '');
    }
    // 单项失败不丢弃另一项的真实配置。通知外层本次加载不完整，下一次进入仍需重试。
    if (trace.status === 'rejected') throw trace.reason;
    if (probe.status === 'rejected') throw probe.reason;
  }, []);

  const toggleChinaISPICMP = async (next: boolean) => {
    if (chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy) return;
    const prev = chinaISPICMPEnabled;
    setChinaISPICMPEnabled(next);
    setChinaISPICMPBusy(true);
    setErr('');
    setMsg('');
    try {
      const res = await apiFetch<{
        china_isp_icmp_enabled?: boolean;
        anomaly_premium_three_isp_only?: boolean;
        anomaly_sensitivity?: string;
        updated_at?: string;
        provisioned_icmp?: number;
      }>('/api/v1/settings/network-probe', {
        method: 'PUT',
        body: JSON.stringify({
          china_isp_icmp_enabled: next,
        }),
      });
      const confirmed = Boolean(res?.china_isp_icmp_enabled);
      setChinaISPICMPEnabled(confirmed);
      if (typeof res?.anomaly_premium_three_isp_only === 'boolean') {
        setAnomalyPremiumOnly(res.anomaly_premium_three_isp_only);
      }
      if (res?.anomaly_sensitivity) {
        setAnomalySensitivity(normalizeAnomalySensitivity(res.anomaly_sensitivity));
      }
      setChinaISPICMPUpdatedAt(res?.updated_at || '');
      const okMsg = confirmed
        ? `已开启中国四网 ICMP 探测${(res?.provisioned_icmp || 0) > 0 ? `（自动补齐 ${res.provisioned_icmp} 条目标）` : ''}，正在向全网节点下发最新配置`
        : '已关闭中国四网 ICMP 探测，后端与全网节点仅保留 TCP 探测';
      setMsg(okMsg);
      notify.success('网络探测策略已更新', okMsg);
    } catch (ex: any) {
      setChinaISPICMPEnabled(prev);
      setChinaISPICMPSyncEpoch((n) => n + 1);
      const m = ex?.message || '更新中国四网 ICMP 开关失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setChinaISPICMPBusy(false);
    }
  };

  const toggleAnomalyPremiumOnly = async (next: boolean) => {
    if (chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy) return;
    const prev = anomalyPremiumOnly;
    setAnomalyPremiumOnly(next);
    setAnomalyPremiumBusy(true);
    setErr('');
    setMsg('');
    try {
      const res = await apiFetch<{
        china_isp_icmp_enabled?: boolean;
        anomaly_premium_three_isp_only?: boolean;
        anomaly_sensitivity?: string;
        updated_at?: string;
      }>('/api/v1/settings/network-probe', {
        method: 'PUT',
        body: JSON.stringify({
          anomaly_premium_three_isp_only: next,
        }),
      });
      const confirmed =
        typeof res?.anomaly_premium_three_isp_only === 'boolean'
          ? res.anomaly_premium_three_isp_only
          : true;
      setAnomalyPremiumOnly(confirmed);
      if (typeof res?.china_isp_icmp_enabled === 'boolean') {
        setChinaISPICMPEnabled(res.china_isp_icmp_enabled);
      }
      if (res?.anomaly_sensitivity) {
        setAnomalySensitivity(normalizeAnomalySensitivity(res.anomaly_sensitivity));
      }
      setChinaISPICMPUpdatedAt(res?.updated_at || '');
      const okMsg = confirmed
        ? '已开启「网络异常只关注三网高级线路」，教育网、Tier-1 等线路仅保留 3D 地球物理传输动效'
        : '已关闭「网络异常只关注三网高级线路」，将对全部线路启用突发异常检测与提示';
      setMsg(okMsg);
      notify.success('网络异常检测范围已更新', okMsg);
    } catch (ex: any) {
      setAnomalyPremiumOnly(prev);
      setAnomalyPremiumSyncEpoch((n) => n + 1);
      const m = ex?.message || '更新网络异常关注范围失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setAnomalyPremiumBusy(false);
    }
  };

  const updateAnomalySensitivity = async (next: AnomalySensitivityLevel) => {
    if (next === anomalySensitivity) return;
    if (chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy) return;
    const prev = anomalySensitivity;
    setAnomalySensitivity(next);
    setAnomalySensitivityBusy(true);
    setErr('');
    setMsg('');
    try {
      const res = await apiFetch<{
        china_isp_icmp_enabled?: boolean;
        anomaly_premium_three_isp_only?: boolean;
        anomaly_sensitivity?: string;
        updated_at?: string;
      }>('/api/v1/settings/network-probe', {
        method: 'PUT',
        body: JSON.stringify({
          anomaly_sensitivity: next,
        }),
      });
      const confirmed = normalizeAnomalySensitivity(res?.anomaly_sensitivity || next);
      setAnomalySensitivity(confirmed);
      if (typeof res?.china_isp_icmp_enabled === 'boolean') {
        setChinaISPICMPEnabled(res.china_isp_icmp_enabled);
      }
      if (typeof res?.anomaly_premium_three_isp_only === 'boolean') {
        setAnomalyPremiumOnly(res.anomaly_premium_three_isp_only);
      }
      setChinaISPICMPUpdatedAt(res?.updated_at || '');
      const meta = ANOMALY_SENSITIVITY_META[confirmed];
      const okMsg = `网络降级研判灵敏度已切换为「${meta.label}」，已同步刷新网络态势、异常区段与告警评估参数`;
      setMsg(okMsg);
      notify.success('研判灵敏度已更新', okMsg);
    } catch (ex: any) {
      setAnomalySensitivity(prev);
      const m = ex?.message || '更新网络降级研判灵敏度失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setAnomalySensitivityBusy(false);
    }
  };

  const updateDefaultSourceHostId = async (nextId: string) => {
    const clean = String(nextId || '').trim();
    if (clean === defaultSourceHostId) return;
    if (chinaISPICMPBusy || anomalyPremiumBusy || anomalySensitivityBusy || defaultSourceBusy) return;
    const prev = defaultSourceHostId;
    setDefaultSourceHostId(clean);
    setDefaultSourceBusy(true);
    setErr('');
    setMsg('');
    try {
      const res = await apiFetch<{
        default_source_host_id?: string;
        updated_at?: string;
      }>('/api/v1/settings/network-probe', {
        method: 'PUT',
        body: JSON.stringify({ default_source_host_id: clean }),
      });
      const confirmed = String(res?.default_source_host_id ?? clean).trim();
      setDefaultSourceHostId(confirmed);
      setChinaISPICMPUpdatedAt(res?.updated_at || '');
      // 同步刷新本机记忆，让管理员切回全球网络页时立即以新默认观测源生效
      const probePool = hosts.filter((h) => h.modules?.net_probe && h.status !== 'retired');
      const resolved = pickDefaultSource(
        probePool.map((h) => ({ id: h.id, iata: h.iata, region: h.region, online: h.online !== false })),
        confirmed
      );
      writePrefString(VIEW_PREF_KEYS.NETWORK_APPLIED_DEFAULT_SRC_ID, confirmed || '__auto_pek__');
      if (resolved?.id) {
        writePrefString(VIEW_PREF_KEYS.NETWORK_SRC_HOST_ID, resolved.id);
      } else {
        writePrefString(VIEW_PREF_KEYS.NETWORK_SRC_HOST_ID, '');
      }
      const pickedHost = confirmed ? probePool.find((h) => h.id === confirmed) : null;
      const okMsg = confirmed
        ? `默认观测源已设为「${pickedHost?.name || confirmed}」，管理端与游客端（若位于白名单内）将同步生效`
        : `默认观测源已恢复为「自动 · 优先 PEK」${resolved ? `（当前解析：${probePool.find((h) => h.id === resolved.id)?.name || resolved.id}）` : ''}`;
      setMsg(okMsg);
      notify.success('默认观测源已更新', okMsg);
    } catch (ex: any) {
      setDefaultSourceHostId(prev);
      const m = ex?.message || '更新默认观测源失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setDefaultSourceBusy(false);
    }
  };

  const saveTraceCfg = async () => {
    if (traceBusy) return;
    setTraceBusy(true);
    setErr('');
    setMsg('');
    try {
      const tokenDraft = traceV4TokenDraft.trim();
      const payload: Record<string, any> = {
        ...traceCfg,
        mode: 'tcp',
        cron_expr: traceFreqPreset === 'cron' ? String(traceCfg.cron_expr || '').trim() : '',
        interval_hours:
          traceFreqPreset === 'cron'
            ? Number(traceCfg.interval_hours) || 24
            : traceFreqPreset === 'custom_hours'
              ? Math.max(1, Number(traceCfg.interval_hours) || 24)
              : Number(traceFreqPreset) || 24,
        max_hops: Math.max(8, Math.min(36, Number(traceCfg.max_hops) || 24)),
        queries: Math.max(1, Math.min(4, Number(traceCfg.queries) || 3)),
        keep_days: Math.max(7, Math.min(365, Number(traceCfg.keep_days) || 90)),
      };
      delete payload.pow_provider;
      if (tokenDraft) {
        payload.api_v4_token = tokenDraft;
      } else {
        delete payload.api_v4_token;
      }
      delete payload.clear_api_v4_token;
      const saved = await apiFetch<any>('/api/v1/settings/net-trace', {
        method: 'PUT',
        body: JSON.stringify(payload),
      });
      setTraceCfg(saved);
      if (tokenDraft) {
        setTraceV4TokenDraft('');
        setShowTraceV4Token(false);
      }
      const okMsg = tokenDraft
        ? 'NextTrace 采集策略与 API v4 Token 已加密保存并立即生效'
        : saved.enabled
          ? '中国四网 NextTrace 路由追踪采集策略已保存并生效'
          : '已关闭中国四网自动路由追踪采集（仍支持页面手动触发）';
      setMsg(okMsg);
      notify.success('路由追踪策略已保存', okMsg);
    } catch (ex: any) {
      const m = ex.message || '保存路由追踪策略失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setTraceBusy(false);
    }
  };

  const clearTraceV4Token = () => {
    if (traceBusy) return;
    setConfirmSheet({
      title: '清除 NextTrace API v4 Token',
      description: '确认清除已加密保存的 NextTrace API v4 Token？清除后将回退到默认接口模式。',
      confirmLabel: '确认清除',
      slideToConfirm: true,
      slideLabel: '滑动以清除 Token',
      tone: 'danger',
      onConfirm: async () => {
        setTraceBusy(true);
        setErr('');
        setMsg('');
        try {
          const saved = await apiFetch<any>('/api/v1/settings/net-trace', {
            method: 'PUT',
            body: JSON.stringify({
              ...traceCfg,
              mode: 'tcp',
              clear_api_v4_token: true,
            }),
          });
          setTraceCfg(saved);
          setTraceV4TokenDraft('');
          setTraceV4TestRes(null);
          const okMsg = '已清除 NextTrace API v4 Token，当前已切换为默认模式';
          setMsg(okMsg);
          notify.success('Token 已清除', okMsg);
        } catch (ex: any) {
          const m = ex.message || '清除 API v4 Token 失败';
          setErr(m);
          notify.error('清除失败', m);
          throw ex;
        } finally {
          setTraceBusy(false);
        }
      },
    });
  };

  const testTraceV4Token = async () => {
    if (traceV4Testing) return;
    setTraceV4Testing(true);
    setErr('');
    setTraceV4TestRes(null);
    try {
      const draft = traceV4TokenDraft.trim();
      const res = await apiFetch<any>('/api/v1/settings/net-trace/test-v4', {
        method: 'POST',
        body: JSON.stringify(draft ? { api_v4_token: draft } : {}),
      });
      setTraceV4TestRes(res);
    } catch (ex: any) {
      setTraceV4TestRes({ ok: false, message: ex.message || '测试 NextTrace API v4 失败' });
    } finally {
      setTraceV4Testing(false);
    }
  };

  const loadTraceNodeStatuses = async () => {
    if (traceNodesLoading) return;
    setTraceNodesLoading(true);
    setErr('');
    try {
      const res = await apiFetch<{ items: any[] }>('/api/v1/network/traces/nodes-status', REVALIDATE);
      setTraceNodeStatuses(res?.items || []);
      setTraceNodesCheckedOnce(true);
    } catch (ex: any) {
      setErr(ex.message || '检测节点 NextTrace 状态失败');
    } finally {
      setTraceNodesLoading(false);
    }
  };

  useEffect(() => {
    if (active && !traceNodesCheckedOnce && !traceNodesLoading) void loadTraceNodeStatuses();
  }, [active]);

  return {
    load,
    props: {
      anomalySensitivityMeta: ANOMALY_SENSITIVITY_META,
      chinaISPICMPEnabled, chinaISPICMPBusy, chinaISPICMPSyncEpoch, chinaISPICMPUpdatedAt, toggleChinaISPICMP,
      anomalyPremiumOnly, anomalyPremiumBusy, anomalyPremiumSyncEpoch, toggleAnomalyPremiumOnly,
      defaultSourceHostId, defaultSourceBusy, updateDefaultSourceHostId,
      anomalySensitivity, anomalySensitivityBusy, updateAnomalySensitivity,
      traceCfg, setTraceCfg, traceFreqPreset, setTraceFreqPreset, traceBusy,
      traceV4TokenDraft, setTraceV4TokenDraft, showTraceV4Token, setShowTraceV4Token,
      traceV4Testing, traceV4TestRes, testTraceV4Token, clearTraceV4Token, saveTraceCfg,
      traceNodeStatuses, traceNodesLoading, traceNodesCheckedOnce, loadTraceNodeStatuses,
    },
  };
}
