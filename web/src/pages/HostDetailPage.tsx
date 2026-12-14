import { retentionFields, retentionDraft, resetRetention, type RetentionDraft } from '../utils/retention';
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowLeft, Terminal, Trash2, Copy, Check, Play, RefreshCw, Shield, ShieldCheck,
  Radio, HardDrive, Settings2, AlertTriangle, Clock, KeyRound, ArrowUpCircle,
  ChevronDown, ChevronRight, MoreHorizontal, WrapText, Info, X,
  ArrowLeftRight, ArrowUpRight, ArrowDownLeft, Activity, Gauge, ChartNoAxesCombined
} from 'lucide-react';
import {
  GlassButton,
  GlassButtonGroup,
  GlassButtonGroupItem,
  GlassButtonGroupSeparator,
  useIsDarkTheme,
} from '@/components/ui/GlassPrimitives';
import { Switch } from '../components/ui/GlassControls';
import {
  apiFetch, REVALIDATE, copyToClipboard, fmtBytes, fmtBps, fmtUptime, fmtRelativeTime,
  healthColor, isHostDataStale
} from '../api';
import { HostTimeline } from '../components/HostTimeline';
import { SelectDropdown } from '../components/SelectDropdown';
import { SegmentedControl } from '../components/SegmentedControl';
import {
  TimeRangePicker,
  TimeRangeValue,
  alignRelativeTimeWindow,
  resolveTimeRange,
  timeRangeFromMs,
} from '../components/TimeRangePicker';
import { DirectSSHButton } from '../components/DirectSSHButton';
import { DirectSSHConnectionsPanel } from '../components/DirectSSHConnectionsPanel';
import { DirectSSHMigratePolicyModal } from '../components/DirectSSHModals';
import { Sheet } from '../components/ui/Sheet';
import {
  StatusPill,
  type StatusTone,
  ConfirmGlassDialog,
  SectionHeader,
  notify,
} from '../components/ui/GlassSurface';
import { HostDetailSkeleton } from '../components/ui/LoadingState';
import { HostFreshness, measuredInterfaces } from '../components/HostFreshness';
import { UsageBar } from '../components/ui/UsageBar';
import { HostStorageSnapshot, SummaryMetric, TrendPanel } from '../components/host-detail/HostMetrics';
import { useVisibilityRefresh } from '../hooks/useVisibilityRefresh';
import { useIsMobile } from '../hooks/useMediaQuery';
import { compareSemver, isAgentUpgradeAvailable, isAgentUpToDateOrNewer, parseSemver, type AgentBuildInfo } from '../utils/semver';
import { useVisualViewport } from '../hooks/useVisualViewport';
import { loadHostIPFamilyMap, resolvePreferredHostPublicIP, saveHostIPFamilyMap, validateSSHUsername } from '../utils/directSsh';
import { VIEW_PREF_KEYS, readPrefTimeRange, writePrefTimeRange } from '../utils/viewPrefs';

type MetricPoint = Record<string, number> & { ts_ms: number };
type MetricWindow = {
  series: MetricPoint[];
  bounds?: { fromMs: number; toMs: number };
  summary?: {
    resolution: 'raw' | '1m' | '1h' | 'mixed';
    sample_count: number;
    partial: boolean;
    peak: Record<string, number>;
    peak_ts_ms?: Record<string, number>;
  };
};
const emptyMetrics: MetricWindow = { series: [] };
const diskUnit = 1024 * 1024;

function metricValue(value: number | undefined, divisor = 1) {
  return value != null && value >= 0 ? value / divisor : null;
}

function metricPoint(s: MetricPoint, key: string, digits = 1, divisor = 1) {
  const v = metricValue(s[key], divisor);
  return [s.ts_ms, v == null ? null : Number(v.toFixed(digits))];
}

interface HostDetailPageProps {
  hostId: string;
  onBack: () => void;
  onDeleted: () => void;
  onUpdated?: () => void;
}

function stripPythonPrefix(raw?: string): string {
  const v = (raw || '').trim();
  if (!v) return '未检出';
  return v.replace(/^python\s*[:：]?\s*/i, '') || v;
}

const EXEC_PRESETS: Array<{ id: string; label: string; script: string }> = [
  {
    id: 'load',
    label: '系统负载 / Top',
    script: 'uptime\necho "--- Top CPU ---"\nps -eo pid,user,%cpu,%mem,comm --sort=-%cpu | head -n 12',
  },
  {
    id: 'disk',
    label: '磁盘与挂载',
    script: 'df -hT\necho "--- Block Devices ---"\nlsblk -o NAME,SIZE,TYPE,FSTYPE,MOUNTPOINT 2>/dev/null || mount | head -n 20',
  },
  {
    id: 'ports',
    label: '监听端口',
    script: 'ss -tulnp 2>/dev/null || netstat -tulnp 2>/dev/null',
  },
  {
    id: 'logs',
    label: '最近系统日志',
    script: 'journalctl -n 50 --no-pager 2>/dev/null || tail -n 50 /var/log/syslog /var/log/messages 2>/dev/null',
  },
];

function makeTimeAxis(spanMs: number) {
  return {
    type: 'time' as const,
    axisLabel: {
      hideOverlap: true,
      fontSize: 12,
      formatter: (val: number) => {
        const d = new Date(val);
        if (spanMs > 24 * 3600 * 1000) {
          return `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
        }
        return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
      },
    },
    splitLine: { show: false },
  };
}

// 坐标与提示颜色由 EChart 统一适配。Canvas 系列颜色按当前主题单独选取。
const trendPalette = {
  light: { primary: '#126C94', secondary: '#AF6D07', detail: '#536D94', extra: '#B95358' },
  dark: { primary: '#6CCDF5', secondary: '#FFCA4D', detail: '#A0B0D4', extra: '#F58A8F' },
};

function trendFrame(spanMs: number) {
  return {
    backgroundColor: 'transparent',
    animationDurationUpdate: 0,
    tooltip: { trigger: 'axis', textStyle: { fontSize: 12 } },
    legend: {
      type: 'scroll', top: 2, left: 0, right: 36, itemWidth: 14, itemHeight: 8,
      pageIconSize: 12, pageTextStyle: { fontSize: 12 }, textStyle: { fontSize: 12 },
    },
    grid: { left: 10, right: 14, top: 42, bottom: 14, containLabel: true },
    xAxis: makeTimeAxis(spanMs),
  };
}

interface MobileExecStickyBarProps {
  timeout: number;
  onTimeoutChange: (v: number) => void;
  running: boolean;
  disabled: boolean;
  onRun: () => void;
}

/** 仅在移动端命令终端 Tab 挂载，隔离 visualViewport 订阅避免影响监控图表重渲染 */
const MobileExecStickyBar: React.FC<MobileExecStickyBarProps> = ({
  timeout,
  onTimeoutChange,
  running,
  disabled,
  onRun,
}) => {
  const vv = useVisualViewport();
  const bottomStyle = vv.keyboardOpen
    ? `${vv.keyboardInset}px`
    : 'var(--hm-bottom-inset)';

  return (
    <div
      style={{
        bottom: bottomStyle,
        paddingLeft: 'max(12px, var(--hm-safe-l))',
        paddingRight: 'max(12px, var(--hm-safe-r))',
      }}
      className="hm-chrome-bar md:hidden fixed inset-x-0 z-20 py-2.5 border-t border-[var(--hm-border)] flex items-center gap-2.5 shadow-[0_-6px_20px_rgba(2,6,23,0.18)]"
    >
      <div className="flex items-center gap-1.5 shrink-0">
        <label htmlFor="hm-mobile-exec-timeout" className="text-xs text-[var(--hm-muted)] whitespace-nowrap">
          超时(s)
        </label>
        <input
          id="hm-mobile-exec-timeout"
          type="number"
          inputMode="numeric"
          min={5}
          max={3600}
          value={timeout}
          onChange={(e) => onTimeoutChange(Number(e.target.value))}
          className="hm-input w-20 h-10 px-2.5 font-mono text-base"
        />
      </div>
      <GlassButton
        size="md"
        material="tinted"
        onClick={onRun}
        disabled={running || disabled}
        iconPosition="start"
        icon={<Play />}
        className="flex-1 min-w-0 hm-primary"
      >
        {running ? '执行中...' : '立即执行'}
      </GlassButton>
    </div>
  );
};

export const HostDetailPage: React.FC<HostDetailPageProps> = ({
  hostId, onBack, onDeleted, onUpdated,
}) => {
  const isMobile = useIsMobile();
  const [detail, setDetail] = useState<any>(null);
  const [refreshing, setRefreshing] = useState(false);
  const [loadErr, setLoadErr] = useState('');
  const [hostIPFamilyMap, setHostIPFamilyMap] = useState<Record<string, 'v4' | 'v6'>>(() => loadHostIPFamilyMap());
  useEffect(() => {
    setHostIPFamilyMap(loadHostIPFamilyMap());
  }, [hostId]);
  const [{ series, summary, bounds }, setMetrics] = useState<MetricWindow>(emptyMetrics);
  const [folders, setFolders] = useState<any[]>([]);
  const [timeRange, setTimeRange] = useState<TimeRangeValue>(() =>
    readPrefTimeRange(VIEW_PREF_KEYS.HOST_DETAIL_TIME_RANGE, {
      fromExpr: 'now-6h',
      toExpr: 'now',
      label: '近 6 小时',
    })
  );
  const [spanMs, setSpanMs] = useState<number>(() => resolveTimeRange(timeRange).spanMs);
  const eventWindow = useMemo(() => alignRelativeTimeWindow(resolveTimeRange(timeRange), 15_000), [timeRange, hostId]);
  useEffect(() => {
    writePrefTimeRange(VIEW_PREF_KEYS.HOST_DETAIL_TIME_RANGE, timeRange);
  }, [timeRange]);
  const [tab, setTab] = useState<'metrics' | 'exec' | 'manage'>('metrics');
  const reqSeqRef = useRef(0);
  const metaInFlight = useRef(false);

  // 即时命令执行状态
  const [execKind, setExecKind] = useState<'shell' | 'python'>('shell');
  const [execRunAs, setExecRunAs] = useState('');
  const [execTimeout, setExecTimeout] = useState(120);
  const [script, setScript] = useState('uname -a\ndf -h /\nfree -h');
  const [running, setRunning] = useState(false);
  const [lastRun, setLastRun] = useState<any>(null);

  // 安装命令与存储状态（O-01：不再自动 GET 签发，改为显式 POST）
  const [installCmds, setInstallCmds] = useState<any>(null);
  const [issuingInstall, setIssuingInstall] = useState(false);
  const [copied, setCopied] = useState('');
  const [msg, setMsg] = useState('');
  const [errMsg, setErrMsg] = useState('');

  // PATCH 语义编辑节点配置弹窗
  const [showEdit, setShowEdit] = useState(false);
  const [editSaving, setEditSaving] = useState(false);
  const [editErr, setEditErr] = useState('');
  const [editForm, setEditForm] = useState<any>(null);
  const [nicOptions, setNicOptions] = useState<Array<{ name: string; state?: string; is_primary?: boolean; addrs?: string[] }>>([]);
  const [nicLoading, setNicLoading] = useState(false);
  const [customNicInput, setCustomNicInput] = useState('');

  // 本节点数据保留策略（节点监控 & 网络数据独立覆写，留空继承全局默认）
  const [hostRetInfo, setHostRetInfo] = useState<{
    default_metrics_keep_days: number;
    default_network_keep_days: number;
    metrics_keep_days: number;
    network_keep_days: number;
  } | null>(null);
  const [hostRetention, setHostRetention] = useState(() => retentionDraft());
  const [hostRetSaving, setHostRetSaving] = useState(false);

  // 免 SSH 在线升级 Agent 与直连 SSH 策略迁移弹窗
  const [serverBuild, setServerBuild] = useState<AgentBuildInfo>({});
  const { version: serverVer = '', agent_modules: targetModules } = serverBuild;
  const [upgrading, setUpgrading] = useState(false);
  const [showMigratePolicy, setShowMigratePolicy] = useState(false);
  const [showSSHAdvanced, setShowSSHAdvanced] = useState(false);

  // 移动端页内摘要折叠 / 便携操作菜单 / 代码块自动换行开关
  const [showSysInfo, setShowSysInfo] = useState(false);
  const [showMobileActions, setShowMobileActions] = useState(false);
  const [wrapExecOutput, setWrapExecOutput] = useState(false);
  const [wrapInstallCmd, setWrapInstallCmd] = useState(false);
  const [wrapUninstallCmd, setWrapUninstallCmd] = useState(false);

  // 高危不可逆操作 Liquid Glass 二次确认弹窗目标（冻结 {id, name} 防止切换主机误操作）
  const [confirmPurgeTarget, setConfirmPurgeTarget] = useState<{ id: string; name: string; days: number } | null>(null);
  const [confirmDeleteTarget, setConfirmDeleteTarget] = useState<{ id: string; name: string } | null>(null);

  const loadHostNICs = async (liveRefresh = false) => {
    setNicLoading(true);
    try {
      const res = await apiFetch<{ items: Array<{ name: string; state?: string; is_primary?: boolean; addrs?: string[] }> }>(
        `/api/v1/hosts/${hostId}/nics${liveRefresh ? '?refresh=1' : ''}`,
        liveRefresh ? REVALIDATE : undefined
      );
      setNicOptions(res?.items || []);
    } catch {
      // 忽略拉取失败，仍可手动输入网卡名
    } finally {
      setNicLoading(false);
    }
  };

  const metricsSeqRef = useRef(0);
  const metricsAbortRef = useRef<AbortController | null>(null);
  const detailHostIdRef = useRef<string>('');
  const detailHasMetricsRef = useRef<boolean | null>(null);
  const aliveRef = useRef(true);

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      metricsAbortRef.current?.abort();
      metricsAbortRef.current = null;
    };
  }, []);

  const loadMetrics = useCallback(async (targetHostId: string, range: TimeRangeValue, refresh = false) => {
    const seq = ++metricsSeqRef.current;
    metricsAbortRef.current?.abort();
    const controller = new AbortController();
    metricsAbortRef.current = controller;
    const win = alignRelativeTimeWindow(resolveTimeRange(range), 15_000);
    setSpanMs(win.spanMs);
    setRefreshing(true);
    try {
      const s = await apiFetch<MetricWindow | MetricPoint[]>(
        `/api/v1/hosts/${targetHostId}/metrics?include_summary=1&from_ms=${win.fromMs}&to_ms=${win.toMs}&max_points=480`,
        { signal: controller.signal, ...(refresh && REVALIDATE) }
      );
      if (!aliveRef.current || seq !== metricsSeqRef.current) return;
      if (detailHostIdRef.current === targetHostId && detailHasMetricsRef.current === false) {
        setMetrics(emptyMetrics);
        return;
      }
      setMetrics({ ...(Array.isArray(s) ? { series: s } : s), bounds: win });
    } catch (e: any) {
      if (controller.signal.aborted || e?.name === 'AbortError' || !aliveRef.current || seq !== metricsSeqRef.current) {
        return;
      }
      // 元信息确认未启用 metrics 模块时忽略指标拉取报错
      if (detailHostIdRef.current === targetHostId && detailHasMetricsRef.current === false) return;
      setLoadErr((prev) => prev || e.message || '加载主机监控指标失败');
    } finally {
      if (aliveRef.current && seq === metricsSeqRef.current) {
        setRefreshing(false);
      }
    }
  }, []);

  const loadMeta = useCallback(async (targetHostId: string, background = false) => {
    if (background && (document.hidden || metaInFlight.current)) return;
    const seq = ++reqSeqRef.current;
    metaInFlight.current = true;
    if (!background) setLoadErr('');
    try {
      const d = await apiFetch(`/api/v1/hosts/${targetHostId}`, REVALIDATE);
      if (!aliveRef.current || seq !== reqSeqRef.current) return;
      detailHostIdRef.current = targetHostId;
      detailHasMetricsRef.current = Boolean(d.host?.modules?.metrics);
      setDetail({ ...d, verifiedAt: Date.now() });
      if (!d.host?.modules?.metrics) {
        metricsAbortRef.current?.abort();
        setMetrics(emptyMetrics);
        setTab((prev) => (prev === 'metrics' ? (d.host?.modules?.ops ? 'exec' : 'manage') : prev));
      }
      return d;
    } catch (e: any) {
      if (!aliveRef.current || seq !== reqSeqRef.current) return;
      if (background) {
        setDetail((prev: any) => prev?.host?.id === targetHostId ? { ...prev, verificationFailed: true } : prev);
        return;
      }
      setLoadErr(e.message || '加载主机详情失败');
      return null;
    } finally {
      if (seq === reqSeqRef.current) metaInFlight.current = false;
    }
  }, []);

  const load = async () => {
    const skipMetrics = detailHostIdRef.current === hostId && detailHasMetricsRef.current === false;
    setRefreshing(true);
    try {
      const tasks: Array<Promise<any>> = [loadMeta(hostId)];
      if (!skipMetrics) {
        tasks.push(loadMetrics(hostId, timeRange, true));
      }
      await Promise.all(tasks);
    } finally {
      if (aliveRef.current) setRefreshing(false);
    }
  };

  // 仅在监控页可见时更新主机快照，独立于历史曲线和编辑表单。
  const watchMetrics = tab === 'metrics' && !showEdit;
  useEffect(() => {
    if (!watchMetrics) return;
    const timer = window.setInterval(() => void loadMeta(hostId, true), 15_000);
    return () => window.clearInterval(timer);
  }, [watchMetrics, hostId, loadMeta]);
  useVisibilityRefresh(() => void loadMeta(hostId, true), 12_000, watchMetrics);

  // 辅助字典仅随 hostId 变化拉取，切换时间窗时保留安装命令。
  useEffect(() => {
    let cancelled = false;
    detailHostIdRef.current = hostId;
    detailHasMetricsRef.current = null;
    setInstallCmds(null);
    setMetrics(emptyMetrics);
    void loadMeta(hostId);
    apiFetch<any[]>('/api/v1/folders?kind=hosts')
      .then((res) => { if (!cancelled) setFolders(res || []); })
      .catch(() => {});
    apiFetch<any>(`/api/v1/storage/retention/hosts/${hostId}`)
      .then((res) => {
        if (cancelled || !res) return;
        setHostRetInfo(res);
        setHostRetention(retentionDraft(res));
      })
      .catch(() => {});
    apiFetch<AgentBuildInfo>('/api/v1/system/info')
      .then((info) => {
        if (!cancelled && info?.version) setServerBuild(info);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [hostId, loadMeta]);

  // Effect 2：监控时序独立并发拉取 + AbortController（与元信息并行，切时间窗不阻塞）
  useEffect(() => {
    if (detailHostIdRef.current === hostId && detailHasMetricsRef.current === false) {
      setMetrics(emptyMetrics);
      return;
    }
    void loadMetrics(hostId, timeRange);
    return () => {
      metricsAbortRef.current?.abort();
    };
  }, [hostId, timeRange, loadMetrics]);

  const openEditModal = () => {
    if (!detail?.host) return;
    const h = detail.host;
    setEditErr('');
    setEditForm({
      name: h.name || '',
      folder_id: h.folder_id || '',
      notes: h.notes || '',
      iata: h.iata || '',
      address: h.address || '',
      profile: h.profile || 'full',
      modules: {
        metrics: !!h.modules?.metrics,
        // hm:if network
        net_probe: !!h.modules?.net_probe,
        // hm:end
        ops: !!h.modules?.ops,
      },
      billing: {
        cycle: h.billing?.cycle || 'monthly',
        reset_schedule_utc: h.billing?.reset_schedule_utc || '01-00:00',
        quota_gb: h.billing?.quota_gb ?? 0,
        billing_mode: h.billing?.billing_mode || 'total',
        p95_mode: h.billing?.p95_mode || 'max_of_both',
        use_binary_unit: !!h.billing?.use_binary_unit,
        include_nics: Array.isArray(h.billing?.include_nics) ? [...h.billing.include_nics] : [],
      },
      inbound: {
        enabled: !!h.inbound?.enabled,
        listen_port: h.inbound?.listen_port || 18445,
        listen_addr: h.inbound?.listen_addr || '',
        advertise_host: h.inbound?.advertise_host || '',
        advertise_port: h.inbound?.advertise_port || 0,
        relay_capable: !!h.inbound?.relay_capable,
        ssh_enabled: !!h.inbound?.ssh_enabled,
        ssh_listen_port: h.inbound?.ssh_listen_port || 0,
        ssh_allowed_users_text: Array.isArray(h.inbound?.ssh_allowed_users) ? h.inbound.ssh_allowed_users.join(', ') : '',
        ssh_max_lease_sec: h.inbound?.ssh_max_lease_sec || 60,
        ssh_require_passkey: !!h.inbound?.ssh_require_passkey,
      },
      public: {
        visible: !!h.public?.visible,
        public_alias: h.public?.public_alias || '',
        show_system: h.public?.show_system ?? true,
        show_bandwidth: h.public?.show_bandwidth ?? true,
        show_billing: !!h.public?.show_billing,
      },
    });
    setCustomNicInput('');
    setShowSSHAdvanced(
      Boolean(
        (h.inbound?.ssh_listen_port || 0) > 0 ||
          (Array.isArray(h.inbound?.ssh_allowed_users) && h.inbound.ssh_allowed_users.length > 0) ||
          ((h.inbound?.ssh_max_lease_sec || 0) > 0 && h.inbound.ssh_max_lease_sec !== 60) ||
          h.inbound?.ssh_require_passkey
      )
    );
    setShowEdit(true);
    loadHostNICs(false);
  };

  /** 严格 PATCH 语义：仅提交实际发生变更的顶层字段，绝不抹除未修改字段 */
  const saveEditPatch = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!detail?.host || !editForm || editSaving) return;
    setEditErr('');
    const orig = detail.host;
    const patch: Record<string, any> = {};

    const trimName = editForm.name.trim();
    if (!trimName) {
      setEditErr('节点名称不能为空');
      return;
    }
    if (trimName !== (orig.name || '')) patch.name = trimName;
    if (editForm.folder_id !== (orig.folder_id || '')) patch.folder_id = editForm.folder_id;
    if (editForm.notes !== (orig.notes || '')) patch.notes = editForm.notes;
    if (editForm.iata.trim().toUpperCase() !== (orig.iata || '').toUpperCase()) patch.iata = editForm.iata.trim().toUpperCase();
    if (editForm.address.trim() !== (orig.address || '')) patch.address = editForm.address.trim();
    if (editForm.profile !== orig.profile) patch.profile = editForm.profile;

    const origMod = orig.modules || {};
    if (
      editForm.modules.metrics !== !!origMod.metrics ||
      // hm:if network
      editForm.modules.net_probe !== !!origMod.net_probe ||
      // hm:end
      editForm.modules.ops !== !!origMod.ops
    ) {
      patch.modules = { ...editForm.modules };
    }

    const origBill = orig.billing || {};
    const cleanNICs: string[] = Array.from(
      new Set((editForm.billing.include_nics || []).map((s: string) => String(s).trim()).filter(Boolean))
    );
    const origNICs: string[] = Array.isArray(origBill.include_nics)
      ? origBill.include_nics.map((s: string) => String(s).trim()).filter(Boolean)
      : [];
    const nextBill = {
      ...origBill,
      cycle: editForm.billing.cycle,
      reset_schedule_utc: editForm.billing.reset_schedule_utc.trim() || '01-00:00',
      quota_gb: Number(editForm.billing.quota_gb) || 0,
      billing_mode: editForm.billing.billing_mode,
      p95_mode: editForm.billing.p95_mode,
      use_binary_unit: !!editForm.billing.use_binary_unit,
      include_nics: cleanNICs,
    };
    if (JSON.stringify({
      cycle: nextBill.cycle, reset_schedule_utc: nextBill.reset_schedule_utc,
      quota_gb: nextBill.quota_gb, billing_mode: nextBill.billing_mode,
      p95_mode: nextBill.p95_mode, use_binary_unit: nextBill.use_binary_unit,
      include_nics: cleanNICs,
    }) !== JSON.stringify({
      cycle: origBill.cycle || 'monthly', reset_schedule_utc: origBill.reset_schedule_utc || '01-00:00',
      quota_gb: origBill.quota_gb ?? 0, billing_mode: origBill.billing_mode || 'total',
      p95_mode: origBill.p95_mode || 'max_of_both', use_binary_unit: !!origBill.use_binary_unit,
      include_nics: origNICs,
    })) {
      patch.billing = nextBill;
    }

    const origIn = orig.inbound || {};
    const lp = Number(editForm.inbound.listen_port) || 0;
    const ap = Number(editForm.inbound.advertise_port) || (editForm.inbound.enabled ? lp : 0);
    const sshPort = Number(editForm.inbound.ssh_listen_port) || 0;
    const sshLease = Number(editForm.inbound.ssh_max_lease_sec) || 60;
    const sshUsers: string[] = Array.from(
      new Set(
        String(editForm.inbound.ssh_allowed_users_text || '')
          .split(/[,\s]+/)
          .map((s) => s.trim())
          .filter(Boolean)
      )
    );
    const origSSHUsers: string[] = Array.isArray(origIn.ssh_allowed_users)
      ? origIn.ssh_allowed_users.map((s: string) => String(s).trim()).filter(Boolean)
      : [];
    const sshPolicyBlocked =
      editForm.profile === 'monitor-only' || !editForm.modules.ops || orig.policy_allow_ops === false;
    const sshEnabled = !sshPolicyBlocked && !!editForm.inbound.ssh_enabled;

    if (sshEnabled) {
      if (sshPort < 0 || sshPort > 65535 || !Number.isInteger(sshPort)) {
        setEditErr('独立 SSH 端口须为 0（复用入站端口）或 1~65535 之间的整数');
        return;
      }
      if (sshPort === 0 && !editForm.inbound.enabled) {
        setEditErr('复用入站端口开启 SSH 时，请同时开启入站监听');
        return;
      }
      if (!Number.isInteger(sshLease) || sshLease < 60 || sshLease > 900) {
        setEditErr('SSH 断连超时须在 60~900 秒之间');
        return;
      }
      const badUser = sshUsers.find((u) => !validateSSHUsername(u));
      if (badUser) {
        setEditErr(`登录账户格式非法：${badUser}`);
        return;
      }
    }

    const nextIn = {
      enabled: !!editForm.inbound.enabled,
      listen_port: editForm.inbound.enabled ? lp : 0,
      listen_addr: editForm.inbound.enabled ? (editForm.inbound.listen_addr.trim() || `:${lp}`) : '',
      advertise_host: editForm.inbound.advertise_host.trim(),
      advertise_port: editForm.inbound.enabled ? ap : 0,
      relay_capable: !!editForm.inbound.enabled && !!editForm.inbound.relay_capable,
      ssh_enabled: sshEnabled,
      ssh_listen_port: sshEnabled ? sshPort : 0,
      ...(origIn.ssh_listen_addr ? { ssh_listen_addr: origIn.ssh_listen_addr } : {}),
      ssh_allowed_users: sshEnabled ? sshUsers : [],
      ssh_max_lease_sec: sshEnabled ? sshLease : 0,
      ssh_require_passkey: sshEnabled && !!editForm.inbound.ssh_require_passkey,
    };
    if (
      nextIn.enabled !== !!origIn.enabled ||
      nextIn.listen_port !== (origIn.listen_port || 0) ||
      nextIn.listen_addr !== (origIn.listen_addr || '') ||
      nextIn.advertise_host !== (origIn.advertise_host || '') ||
      nextIn.advertise_port !== (origIn.advertise_port || 0) ||
      nextIn.relay_capable !== !!origIn.relay_capable ||
      nextIn.ssh_enabled !== !!origIn.ssh_enabled ||
      nextIn.ssh_listen_port !== (origIn.ssh_listen_port || 0) ||
      JSON.stringify(nextIn.ssh_allowed_users) !== JSON.stringify(origSSHUsers) ||
      nextIn.ssh_max_lease_sec !== (origIn.ssh_max_lease_sec || (origIn.ssh_enabled ? 60 : 0)) ||
      nextIn.ssh_require_passkey !== !!origIn.ssh_require_passkey
    ) {
      if (nextIn.enabled && (nextIn.listen_port < 1 || nextIn.listen_port > 65535)) {
        setEditErr('开启入站监听时，本机监听端口必须在 1~65535 之间');
        return;
      }
      patch.inbound = nextIn;
    }

    const origPub = orig.public || {};
    if (
      editForm.public.visible !== !!origPub.visible ||
      editForm.public.public_alias.trim() !== (origPub.public_alias || '') ||
      editForm.public.show_system !== (origPub.show_system ?? true) ||
      editForm.public.show_bandwidth !== (origPub.show_bandwidth ?? true) ||
      editForm.public.show_billing !== !!origPub.show_billing
    ) {
      patch.public = {
        ...origPub,
        ...editForm.public,
        public_alias: editForm.public.public_alias.trim(),
      };
    }

    if (Object.keys(patch).length === 0) {
      setShowEdit(false);
      return;
    }

    setEditSaving(true);
    try {
      await apiFetch(`/api/v1/hosts/${hostId}`, {
        method: 'PUT',
        body: JSON.stringify(patch),
      });
      setShowEdit(false);
      setMsg('节点配置已增量更新，正在推送至 Agent');
      notify.success('节点配置已增量更新', '正在推送至 Agent');
      setErrMsg('');
      await load();
      onUpdated?.();
    } catch (ex: any) {
      setEditErr(ex.message || '保存配置失败');
    } finally {
      setEditSaving(false);
    }
  };

  const runExec = async () => {
    if (running || !script.trim() || !detail?.host || detail.host.id !== hostId) return;
    const targetId = detail.host.id;
    setRunning(true);
    setMsg('');
    setErrMsg('');
    try {
      const run = await apiFetch(`/api/v1/hosts/${targetId}/exec`, {
        method: 'POST',
        idempotent: true,
        body: JSON.stringify({
          kind: execKind,
          script,
          run_as_user: execRunAs.trim(),
          timeout_sec: Math.max(5, Number(execTimeout) || 120),
        }),
      });
      setLastRun(run);
      // 仅在前台查询执行状态，后台等待不消耗轮询次数。
      for (let attempts = 0; attempts < 180;) {
        await new Promise((r) => setTimeout(r, 1000));
        if (!aliveRef.current) return;
        if (document.hidden) continue;
        attempts++;
        const cur = await apiFetch(`/api/v1/runs/${run.id}`, REVALIDATE);
        setLastRun(cur);
        if (!['queued', 'running'].includes(cur.status)) break;
      }
    } catch (e: any) {
      setErrMsg(e.message || '执行命令失败');
    } finally {
      setRunning(false);
    }
  };

  // O-01：显式点击按钮才发 POST 签发一次性安装命令
  const issueInstallCmd = async () => {
    if (issuingInstall || !detail?.host || detail.host.id !== hostId) return;
    const targetId = detail.host.id;
    setIssuingInstall(true);
    setErrMsg('');
    setMsg('');
    try {
      const res = await apiFetch(`/api/v1/hosts/${targetId}/install`, { method: 'POST' });
      setInstallCmds(res);
      setMsg('已重新签发一次性安装命令（60 分钟内有效）');
      notify.success('已重新签发一次性安装命令', '60 分钟内有效');
    } catch (e: any) {
      const m = e.message || '签发安装命令失败';
      setErrMsg(m);
      notify.error('签发安装命令失败', m);
    } finally {
      setIssuingInstall(false);
    }
  };

  const handleCopy = async (k: string, txt: string, toastLabel = '已复制到剪贴板') => {
    const ok = await copyToClipboard(txt);
    if (ok) {
      setCopied(k);
      notify.success(toastLabel);
      setTimeout(() => setCopied(''), 1600);
    } else {
      setErrMsg('剪贴板受限，请手动选中命令复制');
      notify.error('复制失败', '剪贴板受限，请手动选中复制');
    }
  };

  // P0-01 纵深防御：历史清理二次确认 + 冻结目标主机 {id,name}，防止切换主机时误操作其他节点
  const purgeMetrics = (days: number) => {
    if (!detail?.host || detail.host.id !== hostId) {
      setErrMsg('当前主机详情尚未就绪，已中止清理操作');
      return;
    }
    setConfirmPurgeTarget({
      id: detail.host.id,
      name: detail.host.name,
      days,
    });
  };

  const executePurgeMetrics = async (target: { id: string; name: string; days: number }) => {
    setErrMsg('');
    setMsg('');
    try {
      const q = target.days === 0 ? '?purge_all=true' : `?older_than_days=${target.days}`;
      const res = await apiFetch(`/api/v1/hosts/${target.id}/metrics${q}`, { method: 'DELETE' });
      const text = `数据清理完成：释放 ${fmtBytes(res.reclaimed_bytes)}（移除 ${res.removed_files} 个分片文件）`;
      setMsg(text);
      notify.success('历史数据清理完成', `释放 ${fmtBytes(res.reclaimed_bytes)}（${res.removed_files} 个分片）`);
      load();
    } catch (e: any) {
      const m = e.message || '清理历史数据失败';
      setErrMsg(m);
      notify.error('清理历史数据失败', m);
      throw e;
    }
  };

  const saveHostRetentionPolicy = async ({ metrics: mRaw, network: nRaw }: RetentionDraft) => {
    if (!detail?.host || detail.host.id !== hostId) return;
    const targetId = detail.host.id;
    const mDays = mRaw.trim() === '' ? 0 : Number(mRaw.trim());
    const nDays = nRaw.trim() === '' ? 0 : Number(nRaw.trim());
    if (!Number.isInteger(mDays) || mDays < 0 || mDays > 3650 || !Number.isInteger(nDays) || nDays < 0 || nDays > 3650) {
      setErrMsg('保留天数须为 1~3650 之间的整数（留空表示继承全局默认）');
      return;
    }
    setHostRetSaving(true);
    setErrMsg('');
    setMsg('');
    try {
      await apiFetch(`/api/v1/storage/retention/hosts/${targetId}`, {
        method: 'PUT',
        body: JSON.stringify({ metrics_keep_days: mDays, network_keep_days: nDays }),
      });
      const refreshed = await apiFetch<any>(`/api/v1/storage/retention/hosts/${targetId}`);
      if (refreshed) {
        setHostRetInfo(refreshed);
        setHostRetention(retentionDraft(refreshed));
      }
      setMsg('本节点数据保留策略已保存');
      notify.success('本节点数据保留策略已保存');
    } catch (e: any) {
      const m = e.message || '保存本节点数据保留策略失败';
      setErrMsg(m);
      notify.error('保存保留策略失败', m);
    } finally {
      setHostRetSaving(false);
    }
  };

  const upgradeHostAgent = async (force = false) => {
    if (upgrading || !detail?.host || detail.host.id !== hostId) return;
    const targetId = detail.host.id;
    setUpgrading(true);
    setErrMsg('');
    setMsg('');
    try {
      const res = await apiFetch<any>(`/api/v1/hosts/${targetId}/upgrade${force ? '?force=1' : ''}`, {
        method: 'POST',
        body: JSON.stringify(force ? { force: true } : {}),
      });
      if (res?.status === 'failed' && res.migration_required) {
        setErrMsg('请先迁移节点');
        notify.warning('请先迁移节点');
      } else if (res?.status === 'up_to_date') {
        setMsg('已是最新版本');
        notify.info('已是最新版本');
      } else if (res?.status === 'deferred' || res?.deferred || res?.draining) {
        const text = '节点正在使用中，请稍后再试。';
        setErrMsg(text);
        notify.warning('已延后升级', text);
      } else if (res?.status === 'upgraded' && res.online_confirmed !== false) {
        const version = res.target_version || serverVer;
        const text = parseSemver(version) ? `已升级至 v${version.replace(/^v/i, '')}` : '升级完成';
        setMsg(text);
        notify.success(text);
        void load();
        onUpdated?.();
      } else {
        const text = res?.status === 'offline' ? '节点已离线，请稍后再试。' : '升级未完成，请稍后再试。';
        setErrMsg(text);
        notify.warning(text);
      }
    } catch (error) {
      const text = (error as { status?: number })?.status === 403
        ? '暂无升级权限' : '暂时无法确认升级结果，请稍后查看节点版本。';
      setErrMsg(text);
      notify.warning(text);
    } finally {
      setUpgrading(false);
    }
  };

  const togglePublic = async () => {
    if (!detail?.host || detail.host.id !== hostId) return;
    const targetId = detail.host.id;
    setErrMsg('');
    try {
      const h = detail.host;
      const nextVisible = !h.public?.visible;
      await apiFetch(`/api/v1/hosts/${targetId}`, {
        method: 'PUT',
        body: JSON.stringify({ public: { ...h.public, visible: nextVisible } }),
      });
      notify.success(nextVisible ? '已公开到游客只读面板' : '已从游客只读面板隐藏');
      await load();
      onUpdated?.();
    } catch (e: any) {
      const m = e.message || '更新公开状态失败';
      setErrMsg(m);
      notify.error('更新公开状态失败', m);
    }
  };

  const handleDelete = () => {
    if (!detail?.host || detail.host.id !== hostId) {
      setErrMsg('当前主机详情尚未就绪，已中止删除操作');
      return;
    }
    setConfirmDeleteTarget({
      id: detail.host.id,
      name: detail.host.name,
    });
  };

  const executeDeleteHost = async (target: { id: string; name: string }) => {
    setErrMsg('');
    try {
      await apiFetch(`/api/v1/hosts/${target.id}?purge_metrics=true`, { method: 'DELETE' });
      notify.success(`已吊销并删除节点「${target.name}」`);
      onDeleted();
    } catch (e: any) {
      const m = e.message || '删除节点失败';
      setErrMsg(m);
      notify.error('删除节点失败', m);
      throw e;
    }
  };

  const trendColors = useIsDarkTheme() ? trendPalette.dark : trendPalette.light;
  // 图表 1: CPU 分态活动（时间轴）
  const cpuOpt = useMemo(() => {
    const hasBreakdown = series.some((s) => (s.cpu_user_pct || 0) > 0 || (s.cpu_sys_pct || 0) > 0 || (s.cpu_iowait_pct || 0) > 0);
    return {
      ...trendFrame(spanMs),
      yAxis: { type: 'value', max: 100, axisLabel: { fontSize: 12, formatter: '{value}%' } },
      series: hasBreakdown
        ? [
            { name: 'CPU Used %', type: 'line', showSymbol: false, lineStyle: { width: 1.8 }, itemStyle: { color: trendColors.primary }, data: series.map((s) => metricPoint(s, 'cpu_used_pct')) },
            { name: 'User', type: 'line', stack: 'cpu', showSymbol: false, lineStyle: { width: 1.5 }, areaStyle: { opacity: 0.2 }, itemStyle: { color: trendColors.detail }, data: series.map((s) => metricPoint(s, 'cpu_user_pct')) },
            { name: 'System', type: 'line', stack: 'cpu', showSymbol: false, lineStyle: { width: 1.5 }, areaStyle: { opacity: 0.2 }, itemStyle: { color: trendColors.secondary }, data: series.map((s) => metricPoint(s, 'cpu_sys_pct')) },
            { name: 'IOWait', type: 'line', stack: 'cpu', showSymbol: false, lineStyle: { width: 1.5 }, areaStyle: { opacity: 0.2 }, itemStyle: { color: trendColors.extra }, data: series.map((s) => metricPoint(s, 'cpu_iowait_pct')) },
          ]
        : [
            { name: 'CPU Used %', type: 'line', showSymbol: false, lineStyle: { width: 1.8 }, areaStyle: { opacity: 0.15 }, itemStyle: { color: trendColors.primary }, data: series.map((s) => metricPoint(s, 'cpu_used_pct')) },
          ],
    };
  }, [series, spanMs, trendColors]);

  // 图表 2: 物理网卡带宽（时间轴）
  const bwOpt = useMemo(() => ({
    ...trendFrame(spanMs),
    yAxis: { type: 'value', axisLabel: { fontSize: 12, formatter: (v: number) => `${v >= 100 ? v.toFixed(0) : v.toFixed(1)}M` } },
    series: [
      { name: 'TX (Mbps)', type: 'line', showSymbol: false, lineStyle: { width: 1.8 }, areaStyle: { opacity: 0.16 }, itemStyle: { color: trendColors.primary }, data: series.map((s) => metricPoint(s, 'net_tx_bps', 2, 1e6)) },
      { name: 'RX (Mbps)', type: 'line', showSymbol: false, lineStyle: { width: 1.8 }, areaStyle: { opacity: 0.16 }, itemStyle: { color: trendColors.secondary }, data: series.map((s) => metricPoint(s, 'net_rx_bps', 2, 1e6)) },
    ],
  }), [series, spanMs, trendColors]);

  // 图表 3: 内存 & Load 双 Y 轴（增大 top 并启用 containLabel 避让右上角全屏按钮与刻度）
  const memOpt = useMemo(() => ({
    ...trendFrame(spanMs),
    yAxis: [
      { type: 'value', max: 100, axisLabel: { fontSize: 12, formatter: '{value}%' } },
      { type: 'value', axisLabel: { fontSize: 12, formatter: (v: number) => v.toFixed(1) }, splitLine: { show: false } },
    ],
    series: [
      { name: 'RAM Used %', type: 'line', yAxisIndex: 0, showSymbol: false, lineStyle: { width: 1.8 }, areaStyle: { opacity: 0.2 }, itemStyle: { color: trendColors.primary }, data: series.map((s) => metricPoint(s, 'mem_used_pct')) },
      { name: 'Load 1m', type: 'line', yAxisIndex: 1, showSymbol: false, lineStyle: { width: 1.5 }, itemStyle: { color: trendColors.secondary }, data: series.map((s) => metricPoint(s, 'load1', 2)) },
      { name: 'Load 5m', type: 'line', yAxisIndex: 1, showSymbol: false, lineStyle: { width: 1.5, type: 'dashed' }, itemStyle: { color: trendColors.detail }, data: series.map((s) => metricPoint(s, 'load5', 2)) },
    ],
  }), [series, spanMs, trendColors]);

  // 图表 4: DiskIO 吞吐 & %util 趋势图（启用 containLabel 与充足留白确保左右 Y 轴刻度 100% 完整可见）
  const hasDiskIO = useMemo(
    () => series.some((s) => (s.disk_io_util_pct ?? -1) >= 0 || (s.disk_read_bps || 0) > 0 || (s.disk_write_bps || 0) > 0),
    [series]
  );
  const diskOpt = useMemo(() => ({
    ...trendFrame(spanMs),
    yAxis: [
      { type: 'value', axisLabel: { fontSize: 12, formatter: (v: number) => `${v >= 100 ? v.toFixed(0) : v.toFixed(1)} MB/s` } },
      { type: 'value', min: 0, max: 100, axisLabel: { fontSize: 12, formatter: '{value}%' }, splitLine: { show: false } },
    ],
    series: [
      { name: '读吞吐 (MB/s)', type: 'line', yAxisIndex: 0, showSymbol: false, lineStyle: { width: 1.5 }, areaStyle: { opacity: 0.15 }, itemStyle: { color: trendColors.primary }, data: series.map((s) => metricPoint(s, 'disk_read_bps', 2, diskUnit)) },
      { name: '写吞吐 (MB/s)', type: 'line', yAxisIndex: 0, showSymbol: false, lineStyle: { width: 1.5 }, areaStyle: { opacity: 0.15 }, itemStyle: { color: trendColors.secondary }, data: series.map((s) => metricPoint(s, 'disk_write_bps', 2, diskUnit)) },
      { name: 'Disk %util', type: 'line', yAxisIndex: 1, showSymbol: false, lineStyle: { width: 1.5 }, itemStyle: { color: trendColors.detail }, data: series.map((s) => metricPoint(s, 'disk_io_util_pct')) },
    ],
  }), [series, spanMs, trendColors]);

  // 图表 5: Socket TCP 连接状态趋势图
  const hasSocketStats = useMemo(
    () => series.some((s) => (s.tcp_estab ?? -1) >= 0 || (s.sockets_used ?? -1) >= 0),
    [series]
  );
  const socketOpt = useMemo(() => ({
    ...trendFrame(spanMs),
    yAxis: { type: 'value', axisLabel: { fontSize: 12 } },
    series: [
      { name: 'ESTABLISHED', type: 'line', showSymbol: false, lineStyle: { width: 1.8 }, areaStyle: { opacity: 0.15 }, itemStyle: { color: trendColors.primary }, data: series.map((s) => metricPoint(s, 'tcp_estab', 0)) },
      { name: 'TIME_WAIT', type: 'line', showSymbol: false, lineStyle: { width: 1.5 }, itemStyle: { color: trendColors.secondary }, data: series.map((s) => metricPoint(s, 'tcp_tw', 0)) },
      { name: 'Sockets Used', type: 'line', showSymbol: false, lineStyle: { width: 1.5, type: 'dashed' }, itemStyle: { color: trendColors.detail }, data: series.map((s) => metricPoint(s, 'sockets_used', 0)) },
      { name: 'UDP InUse', type: 'line', showSymbol: false, lineStyle: { width: 1.5 }, itemStyle: { color: trendColors.extra }, data: series.map((s) => metricPoint(s, 'udp_inuse', 0)) },
    ],
  }), [series, spanMs, trendColors]);

  // 保留末点读数，窗口峰值由服务端在抽样前计算。旧服务端仅标记图中最大值。
  const chartSummary = useMemo(() => {
    const last = series[series.length - 1];
    const peaks = summary?.peak;
    const peak = (key: string) => peaks?.[key] ?? Math.max(-1, ...series.map((s) => s[key] ?? -1));
    const bwKey = peak('net_tx_bps') > peak('net_rx_bps') ? 'net_tx_bps' : 'net_rx_bps';
    const time = (key: string) => {
      const ts = summary?.peak_ts_ms?.[key];
      return ts ? new Date(ts).toLocaleString() : undefined;
    };
    return {
      hasSeries: !!last,
      peakLabel: !summary ? '图中最高' : summary.partial ? '可见最高' : '峰值',
      curCpu: metricValue(last?.cpu_used_pct),
      peakCpu: peak('cpu_used_pct'),
      curTxMbps: metricValue(last?.net_tx_bps, 1e6),
      curRxMbps: metricValue(last?.net_rx_bps, 1e6),
      peakBwMbps: peak(bwKey) / 1e6,
      curMem: metricValue(last?.mem_used_pct),
      curLoad1: metricValue(last?.load1),
      peakMem: peak('mem_used_pct'),
      curDiskReadMBs: metricValue(last?.disk_read_bps, diskUnit),
      curDiskWriteMBs: metricValue(last?.disk_write_bps, diskUnit),
      peakDiskMBs: metricValue(peaks?.disk_total_bps, diskUnit),
      peakDiskUtil: peak('disk_io_util_pct'),
      curEstab: metricValue(last?.tcp_estab),
      peakEstab: peak('tcp_estab'),
      bwKey, time,
    };
  }, [series, summary]);

  const hostMatched = Boolean(detail?.host && detail.host.id === hostId);

  if (loadErr && !hostMatched) {
    return (
      <div className="hm-card p-8 text-center space-y-3.5">
        <AlertTriangle className="w-8 h-8 text-hm-error mx-auto" />
        <div className="text-sm text-hm-error">{loadErr}</div>
        <div className="flex justify-center gap-2">
          <GlassButton size="sm" onClick={onBack}>返回总览</GlassButton>
          <GlassButton
            size="sm"
            material="tinted"
            onClick={load}
            className="hm-primary"
          >
            重试
          </GlassButton>
        </div>
      </div>
    );
  }

  if (!hostMatched) return <HostDetailSkeleton />;

  const h = detail.host;
  const lat = detail.latest;
  const bill = detail.billing;
  const binaryUnit = !!h.billing?.use_binary_unit;
  const stale = h.modules?.metrics ? isHostDataStale(detail.online, lat?.ts_ms) : !detail.online;
  const cfgDes = h.desired_config_version ?? 0;
  const cfgApp = h.applied_config_version ?? 0;
  const cfgSyncing = cfgDes > cfgApp;
  const agentVer = h.capabilities?.agent_version || '';
  const installedModules = h.capabilities?.build_modules;
  const agentHasUpgrade = Boolean(detail.online && h.kind === 'agent' &&
    isAgentUpgradeAvailable(agentVer, serverVer, installedModules, targetModules));
  const forceReinstall = isAgentUpToDateOrNewer(agentVer, serverVer, installedModules, targetModules);
  const upgradeLabel = agentHasUpgrade && compareSemver(agentVer, serverVer) === 0
    ? '更新节点构建' : serverVer ? `升级至 ${serverVer}` : '升级节点';
  const billHasQuota = Boolean(bill && bill.quota_bytes > 0);
  const billQuotaPct = billHasQuota
    ? Number.isFinite(bill.quota_used_pct) && bill.quota_used_pct > 0
      ? bill.quota_used_pct
      : (bill.billed_bytes * 100) / bill.quota_bytes
    : null;

  const detailPubIP = resolvePreferredHostPublicIP(
    h.id,
    detail.public_ipv4,
    detail.public_ipv6,
    hostIPFamilyMap,
    h.address
  );

  const setDetailIPFamily = (nextFamily: 'v4' | 'v6') => {
    if (!detailPubIP?.hasBoth || detailPubIP.family === nextFamily) return;
    setHostIPFamilyMap((prev) => {
      const next: Record<string, 'v4' | 'v6'> = { ...prev, [h.id]: nextFamily };
      saveHostIPFamilyMap(next);
      return next;
    });
  };

  const toggleDetailIPFamily = () => {
    if (!detailPubIP?.hasBoth) return;
    setDetailIPFamily(detailPubIP.family === 'v4' ? 'v6' : 'v4');
  };

  const execStatusTone = (st: string): StatusTone => {
    if (st === 'success') return 'ok';
    if (st === 'running' || st === 'queued') return 'info';
    if (st === 'outcome_unknown' || st === 'link_lost' || st === 'cancelled') return 'warn';
    return 'error';
  };

  const trendProps = {
    height: isMobile ? 200 : 220,
    fullscreenSubtitle: h.name,
    onTimeRangeSelect: (from: number, to: number) => setTimeRange(timeRangeFromMs(from, to)),
  };
  const tabOptions = [
    ...(h.modules?.metrics ? [{ value: 'metrics' as const, label: isMobile ? '监控' : '系统监控', icon: <Activity /> }] : []),
    ...(h.modules?.ops ? [{ value: 'exec' as const, label: isMobile ? '终端' : '命令终端', icon: <Terminal /> }] : []),
    { value: 'manage' as const, label: isMobile ? '治理' : '安装与存储治理', icon: <Settings2 /> },
  ];
  const systemName = h.capabilities?.distro || h.capabilities?.os || '—';
  const systemArch = h.capabilities?.arch || '—';
  const sshProps = {
    host: h,
    online: detail.online,
    publicIPv4: detail.public_ipv4,
    publicIPv6: detail.public_ipv6,
    preferredFamily: detailPubIP ? (detailPubIP.family === 'v6' ? 'ipv6' as const : 'ipv4' as const) : undefined,
    preferredIP: detailPubIP?.ip,
  };

  return (
    <div className="min-w-0 space-y-3 md:space-y-4">
      <header className="hm-card min-w-0" aria-labelledby="hm-host-detail-heading">
        <div className="p-3.5 md:px-5 md:py-4">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="flex min-w-0 flex-1 items-start gap-3 md:basis-80">
              {!isMobile && (
                <GlassButton
                  size="sm"
                  onClick={onBack}
                  title="返回节点总览"
                  aria-label="返回节点总览"
                  icon={<ArrowLeft />}
                  className="w-8 !px-0 shrink-0"
                />
              )}
              <div className="min-w-0 flex-1">
                <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1.5 md:min-h-8">
                  <h1 id="hm-host-detail-heading" className="min-w-0 text-lg font-semibold leading-snug tracking-tight text-[var(--hm-text)] [overflow-wrap:anywhere] md:text-xl">
                    {h.name}
                  </h1>
                  <StatusPill tone={!detail.online ? 'neutral' : stale ? 'warn' : 'ok'} dot className="text-xs">
                    {!detail.online ? '离线' : stale ? '在线 · 采样延迟' : '在线'}
                  </StatusPill>
                  {h.iata && <span className="font-mono text-xs font-semibold text-[var(--hm-gold-text)] [overflow-wrap:anywhere]">{h.iata}</span>}
                  <span className="text-xs text-[var(--hm-muted)]">
                    {h.profile === 'ops-lite' ? '轻量运维' : h.profile === 'monitor-only' ? '仅监控' : '标准'}
                  </span>
                </div>
              </div>
              {isMobile && (
                <GlassButtonGroup material="clear" size="sm" aria-label="节点快捷操作" className="shrink-0">
                  <GlassButtonGroupItem onClick={load} disabled={refreshing} aria-label="刷新节点数据" title="刷新节点数据">
                    <RefreshCw className={refreshing ? 'animate-spin' : undefined} />
                  </GlassButtonGroupItem>
                  <GlassButtonGroupSeparator />
                  <GlassButtonGroupItem onClick={() => setShowMobileActions(true)} aria-label="节点更多操作" title="节点更多操作">
                    <MoreHorizontal />
                  </GlassButtonGroupItem>
                </GlassButtonGroup>
              )}
            </div>
            {!isMobile && (
              <div className="flex max-w-full flex-wrap items-center gap-2">
                <DirectSSHButton {...sshProps} size="pill" label="SSH" />
                {agentHasUpgrade && (
                  <GlassButton
                    size="sm"
                    material="clear"
                    tone="warn"
                    onClick={() => upgradeHostAgent(false)}
                    disabled={upgrading}
                    title="升级节点"
                    className="max-w-full !h-auto min-h-8 !whitespace-normal [overflow-wrap:anywhere]"
                    iconPosition="start"
                    icon={<ArrowUpCircle />}
                  >
                    {upgrading ? '正在升级' : upgradeLabel}
                  </GlassButton>
                )}
                <GlassButtonGroup material="clear" size="sm" aria-label="节点操作">
                  <GlassButtonGroupItem onClick={openEditModal}>
                    <Settings2 />
                    <span>配置</span>
                  </GlassButtonGroupItem>
                  <GlassButtonGroupSeparator />
                  <GlassButtonGroupItem onClick={load} disabled={refreshing} title="刷新节点最新数据">
                    <RefreshCw className={refreshing ? 'animate-spin' : undefined} />
                    <span>刷新</span>
                  </GlassButtonGroupItem>
                </GlassButtonGroup>
              </div>
            )}
          </div>

          <div className="mt-1.5 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs text-[var(--hm-text-secondary)] md:pl-11">
            {detailPubIP && (
              <div className="flex min-w-0 items-center gap-2">
                {!isMobile && detailPubIP.hasBoth ? (
                  <button
                    type="button"
                    onClick={toggleDetailIPFamily}
                    title={`点击切换公网 ${detailPubIP.family === 'v4' ? 'IPv6' : 'IPv4'}（同时决定 SSH 连接协议）`}
                    className="inline-flex min-h-7 shrink-0 items-center gap-1 rounded-md font-medium text-[var(--hm-accent)] hover:underline"
                  >
                    {detailPubIP.family === 'v6' ? 'IPv6' : 'IPv4'}
                    <ArrowLeftRight className="size-3.5" />
                  </button>
                ) : (
                  <span className="shrink-0 font-medium text-[var(--hm-muted)]">{detailPubIP.family === 'v6' ? 'IPv6' : 'IPv4'}</span>
                )}
                <code className="min-w-0 select-all font-mono text-[13px] text-[var(--hm-text)] [overflow-wrap:anywhere]">{detailPubIP.ip}</code>
                <button
                  type="button"
                  onClick={() => handleCopy('detail-ip', detailPubIP.ip, isMobile ? '已复制节点公网 IP' : '已复制公网 IP')}
                  title={copied === 'detail-ip' ? '已复制公网 IP' : '复制公网 IP'}
                  aria-label={isMobile ? '复制节点 IP' : '复制公网 IP'}
                  className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-[var(--hm-muted)] hover:bg-[var(--hm-surface-2)] hover:text-[var(--hm-accent)] md:size-7"
                >
                  {copied === 'detail-ip' ? <Check className="size-3.5 text-[var(--hm-accent)]" /> : <Copy className="size-3.5" />}
                </button>
              </div>
            )}
            {h.actual_listen && (
              <span className="min-w-0 [overflow-wrap:anywhere]">
                监听 <code className="font-mono text-[var(--hm-text)]">{h.actual_listen}</code>
              </span>
            )}
            {cfgSyncing ? (
              <StatusPill tone="warn" dot pulse className="text-xs">
                配置同步中 v{cfgApp}/{cfgDes}
              </StatusPill>
            ) : (
              <span className="text-[var(--hm-muted)]">配置 {cfgDes > 0 ? `v${cfgApp} 已同步` : '已就绪'}</span>
            )}
            {h.inbound?.enabled && !h.actual_listen && (
              <span className="min-w-0 text-[var(--hm-gold-text)] [overflow-wrap:anywhere]">
                入站 {h.inbound.listen_addr || `:${h.inbound.listen_port}`}
                {h.inbound_error
                  ? '（异常）'
                  : detail.online && !cfgSyncing && h.policy_allow_inbound === false
                    ? '（未开启本机监听）'
                    : '（等待生效）'}
              </span>
            )}
          </div>

          {isMobile && (
            <div className="mt-3 flex flex-wrap items-center gap-2">
              <div className="min-w-0 flex-[1_1_9rem]">
                <DirectSSHButton {...sshProps} size="mobile-primary" />
              </div>
              {detailPubIP?.hasBoth && (
                <SegmentedControl
                  value={detailPubIP.family}
                  onChange={setDetailIPFamily}
                  aria-label="公网 IP 和 SSH 连接协议"
                  mono
                  size="md"
                  className="flex-[1_1_8.75rem] [&_button]:flex-1"
                  options={[
                    { value: 'v4', label: 'IPv4' },
                    { value: 'v6', label: 'IPv6' },
                  ]}
                />
              )}
            </div>
          )}
        </div>

        <div className="rounded-b-[inherit] border-t border-[var(--hm-border)] px-3.5 md:px-5">
          {isMobile && (
            <button
              type="button"
              aria-expanded={showSysInfo}
              aria-controls="hm-host-system"
              onClick={() => setShowSysInfo((v) => !v)}
              className="flex min-h-11 w-full items-center gap-2 text-left text-xs text-[var(--hm-muted)]"
            >
              <Info className="size-4 shrink-0 text-[var(--hm-accent)]" />
              <span className="shrink-0 font-medium text-[var(--hm-text)]">系统信息</span>
              <span className="min-w-0 flex-1 truncate">{systemName} · {systemArch}</span>
              {showSysInfo ? <ChevronDown className="size-4 shrink-0" /> : <ChevronRight className="size-4 shrink-0" />}
            </button>
          )}
          <dl
            id="hm-host-system"
            className={`${showSysInfo ? 'grid' : 'hidden'} grid-cols-2 gap-x-4 gap-y-3 pb-3.5 text-xs text-[var(--hm-muted)] [overflow-wrap:anywhere] md:grid md:grid-cols-3 md:py-3 xl:grid-cols-[1.85fr_1fr_1.6fr_1.5fr_1fr_1.2fr] [&_dd]:mt-1 [&_dd]:font-medium [&_dd]:text-[var(--hm-text)]`}
          >
            <div className="col-span-2 min-w-0 md:col-span-1">
              <dt>节点 ID</dt>
              <dd>
                <button
                  type="button"
                  onClick={() => handleCopy('host-id', h.id, '已复制节点 ID')}
                  title={copied === 'host-id' ? '已复制节点 ID' : `点击复制节点 ID：${h.id}`}
                  aria-label={`复制节点 ID ${h.id}`}
                  className="inline-flex max-w-full items-center gap-1.5 rounded-sm text-left hover:text-[var(--hm-accent)]"
                >
                  <code className="min-w-0 font-mono">{h.id}</code>
                  {copied === 'host-id' ? <Check className="size-3.5 shrink-0 text-[var(--hm-accent)]" /> : <Copy className="size-3.5 shrink-0 text-[var(--hm-muted)]" />}
                </button>
              </dd>
            </div>
            <div>
              <dt>Agent</dt>
              <dd><span className={agentHasUpgrade ? 'font-semibold text-[var(--hm-gold-text)]' : ''}>{agentVer || '未知'}</span></dd>
            </div>
            <div>
              <dt>系统 / 架构</dt>
              <dd>{systemName} · {systemArch}</dd>
            </div>
            <div>
              <dt>Kernel</dt>
              <dd>{h.capabilities?.kernel || '—'}</dd>
            </div>
            <div>
              <dt>Python</dt>
              <dd>{stripPythonPrefix(h.capabilities?.python_version)}</dd>
            </div>
            <div className="col-span-2 md:col-span-1">
              <dt>ICMP 能力</dt>
              <dd>{h.capabilities?.icmp_v4_ok ? 'v4 ✓' : 'v4 不可用'} / {h.capabilities?.icmp_v6_ok ? 'v6 ✓' : 'v6 不可用'}</dd>
            </div>
          </dl>
        </div>
      </header>

      <div className="flex items-center justify-between gap-3 mobile:sticky mobile:top-[var(--hm-sticky-top)] mobile:z-10">
        <SegmentedControl
          aria-label="节点详情视图"
          value={tab}
          onChange={setTab}
          options={tabOptions}
          fill={isMobile}
          size={isMobile ? 'lg' : 'md'}
          className="mobile:[&_button]:px-1.5"
        />
        {tab === 'metrics' && (
          <div className="hidden items-center gap-2 text-xs text-[var(--hm-muted)] md:flex">
            <Clock className="size-3.5 shrink-0" />
            {lat?.ts_ms ? `采样 ${fmtRelativeTime(lat.ts_ms)}` : '暂无监控样本'}
          </div>
        )}
      </div>

      {/* 入站监听提示 / SSH 异常 / 时钟偏移告警 / 陈旧数据提示 */}
      {h.policy_allow_ops === true && h.policy_allow_inbound === false && detail.online && (
        <div className="p-3.5 rounded-[14px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn text-xs flex flex-wrap items-center justify-between gap-2.5">
          <div className="flex items-start gap-2.5">
            <ShieldCheck className="w-4 h-4 shrink-0 mt-0.5" />
            <div>
              <div className="font-semibold">当前节点未开启入站监听</div>
              <div className="text-xs opacity-85 mt-0.5">
                开启入站监听后即可使用 SSH，节点的证书与历史数据保持不变。
              </div>
            </div>
          </div>
          <GlassButton
            size="sm"
            material="clear"
            tone="warn"
            onClick={() => setShowMigratePolicy(true)}
            className="mobile:w-full shrink-0"
          >
            开启入站监听
          </GlassButton>
        </div>
      )}
      {h.ssh_error && (
        <div className="p-3.5 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs flex items-start gap-2.5">
          <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
          <div className="min-w-0">
            <div className="font-semibold">SSH 异常</div>
            <div className="font-mono text-xs mt-0.5 break-all opacity-90">{h.ssh_error}</div>
          </div>
        </div>
      )}
      {h.inbound_error && (
        <div className="p-3.5 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs flex items-start gap-2.5">
          <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
          <div className="min-w-0">
            <div className="font-semibold">入站监听异常</div>
            <div className="font-mono text-xs mt-0.5 break-all opacity-90">{h.inbound_error}</div>
          </div>
        </div>
      )}
      {Math.abs(h.clock_offset_ms || 0) > 5000 && (
        <div className="p-3.5 rounded-[14px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn text-xs flex items-start gap-2.5">
          <Clock className="w-4 h-4 shrink-0 mt-0.5" />
          <span>检测到该节点时钟与服务端偏差 {(h.clock_offset_ms / 1000).toFixed(1)} 秒，建议检查 NTP 同步以保证账单与日志时间戳准确。</span>
        </div>
      )}
      {stale && (
        <div className="p-3 rounded-[14px] hm-card-subtle text-[var(--hm-text-secondary)] text-xs flex flex-wrap items-center justify-between gap-1.5">
          <span className="flex items-center gap-2">
            <Clock className="w-3.5 h-3.5 text-hm-warn shrink-0" />
            {!detail.online ? '当前节点离线，显示最近的快照' : '最新样本距今超过 45 秒'}
          </span>
          <span className="font-mono text-[var(--hm-muted)]">{lat?.ts_ms ? `最近采样 ${fmtRelativeTime(lat.ts_ms)}` : '暂无监控样本'}</span>
        </div>
      )}

      {msg && (
        <div role="status" className="p-3 rounded-[14px] bg-hm-accent/12 border border-hm-accent/28 text-hm-accent text-xs flex items-center justify-between gap-2">
          <span className="min-w-0 break-words font-medium">{msg}</span>
          <button
            type="button"
            onClick={() => setMsg('')}
            aria-label="关闭消息"
            className="hm-pill-btn size-7 !p-0 mobile:min-w-[32px] mobile:min-h-[32px] shrink-0"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}
      {errMsg && (
        <div role="alert" className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs flex items-center justify-between gap-2">
          <span className="min-w-0 break-words font-medium">{errMsg}</span>
          <button
            type="button"
            onClick={() => setErrMsg('')}
            aria-label="关闭错误"
            className="hm-pill-btn size-7 !p-0 mobile:min-w-[32px] mobile:min-h-[32px] shrink-0"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}

      {!h.modules?.metrics && (
        <>
          <div className="flex justify-end">
            <TimeRangePicker value={timeRange} onChange={setTimeRange} onManualRefresh={() => setTimeRange({ ...timeRange })} />
          </div>
          <HostTimeline hostId={hostId} fromMs={eventWindow.fromMs} toMs={eventWindow.toMs}
            onZoom={(from, to) => setTimeRange(timeRangeFromMs(from, to))} />
        </>
      )}
      {tab === 'metrics' && (
        <div className="space-y-4">
          {(detail.verificationFailed || loadErr) && (
            <div role="status" className="text-xs text-hm-warn">
              {loadErr || '本次刷新失败，当前显示上次核验的数据'}
            </div>
          )}
          <section aria-label="最新采样与账期流量" className="hm-card overflow-hidden">
            <dl className="grid grid-cols-2 tabular-nums lg:grid-cols-4 [&>div:nth-child(even)]:border-l [&>div]:border-[var(--hm-border)] max-lg:[&>div:nth-child(n+3)]:border-t lg:[&>div:nth-child(3)]:border-l">
              <SummaryMetric
                icon={<Activity />}
                label="健康分"
                value={lat ? lat.health_score.toFixed(1) : '—'}
                secondary={
                  <span className="inline-flex items-center gap-1.5">
                    <span
                      aria-hidden="true"
                      className="size-2 rounded-full"
                      style={{ backgroundColor: stale ? 'var(--hm-muted)' : healthColor(lat?.health_score) }}
                    />
                    {stale ? '快照数据' : !lat ? '暂无样本' : lat.health_score >= 90 ? '状态优良' : lat.health_score >= 70 ? '负载平稳' : '建议关注'}
                  </span>
                }
                footer={
                  <>
                    运行时长 <strong className="font-semibold">{fmtUptime(lat?.uptime_sec)}</strong>
                    <span data-no-num-anim="1" className="block text-[var(--hm-muted)] md:hidden">
                      {lat?.ts_ms ? `采样 ${fmtRelativeTime(lat.ts_ms)}` : '暂无监控样本'}
                    </span>
                  </>
                }
              />
              <SummaryMetric
                icon={<ArrowUpRight />}
                label="周期出站 TX"
                value={fmtBytes(bill?.tx_bytes, binaryUnit)}
                secondary={<>{stale ? '快照' : '实时'} {fmtBps(lat?.net_tx_bps)}</>}
                footer={<>TX 95th <strong className="font-semibold">{bill ? `${bill.tx_p95_mbps.toFixed(1)} Mbps` : '—'}</strong></>}
              />
              <SummaryMetric
                icon={<ArrowDownLeft />}
                label="周期入站 RX"
                value={fmtBytes(bill?.rx_bytes, binaryUnit)}
                secondary={<>{stale ? '快照' : '实时'} {fmtBps(lat?.net_rx_bps)}</>}
                footer={<>RX 95th <strong className="font-semibold">{bill ? `${bill.rx_p95_mbps.toFixed(1)} Mbps` : '—'}</strong></>}
              />
              <SummaryMetric
                icon={<Gauge />}
                label="周期流量"
                value={
                  <span title={`计费网卡 ${measuredInterfaces(detail) || '暂无网卡记录'}`}>
                    {fmtBytes(bill?.billed_bytes, binaryUnit)}
                  </span>
                }
                indicator={billQuotaPct !== null && (
                  <span className={`font-semibold ${billQuotaPct >= 95
                    ? 'text-hm-error'
                    : billQuotaPct >= 80 ? 'text-[var(--hm-gold-text)]' : 'text-[var(--hm-accent)]'}`}>
                    {billQuotaPct.toFixed(billQuotaPct >= 100 ? 0 : 1)}%
                  </span>
                )}
                secondary={billHasQuota && billQuotaPct !== null ? (
                  <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                    <span data-no-num-anim="1">配额 {fmtBytes(bill.quota_bytes, binaryUnit)}</span>
                    <div className="flex flex-[1_1_2.5rem]"><UsageBar percent={billQuotaPct} critical={95} /></div>
                  </div>
                ) : (
                  <>{h.billing?.cycle === 'weekly' ? '周结' : h.billing?.cycle === 'rolling_30d' ? '滚动 30 天' : '月结'} · 未设上限</>
                )}
                footer={bill ? <>计费 95th <strong className="font-semibold">{bill.billed_p95_mbps.toFixed(1)} Mbps</strong></> : '暂无峰值样本'}
              />
            </dl>
          </section>

          <HostFreshness detail={detail} />
          <div className="flex min-w-0 flex-wrap items-center justify-between gap-2 pt-1">
            <h2 className="flex items-center gap-2 text-base font-semibold text-[var(--hm-text)]">
              <ChartNoAxesCombined aria-hidden="true" className="size-4 text-[var(--hm-accent)]" />
              监控趋势
            </h2>
            <TimeRangePicker value={timeRange} onChange={setTimeRange} onManualRefresh={load} />
          </div>

          {bounds && (
            <HostTimeline hostId={hostId} fromMs={bounds.fromMs} toMs={bounds.toMs}
              onZoom={(from, to) => setTimeRange(timeRangeFromMs(from, to))} />
          )}

          {summary && series.length > 0 && (
            <div className="text-xs text-[var(--hm-muted)] tabular-nums">
              {{ raw: '原始采样', '1m': '按分钟聚合', '1h': '按小时聚合', mixed: '混合粒度' }[summary.resolution]}
              {' · '}{summary.sample_count.toLocaleString()} 个样本，展示 {series.length} 个点
              {summary.partial && ' · 部分历史时段只有汇总数据，最高值为估算，缺失指标留空'}
            </div>
          )}

          <div className="grid grid-cols-1 gap-3 md:gap-4 lg:grid-cols-2">
            <TrendPanel
              {...trendProps}
              title="CPU 使用率"
              fullscreenTitle="CPU 分态活动分析（User / System / IOWait）"
              option={cpuOpt}
            >
              {chartSummary.hasSeries && (
                <>
                  <span>末值 <b>{chartSummary.curCpu !== null ? `${chartSummary.curCpu.toFixed(1)}%` : '—'}</b></span>
                  <span>{chartSummary.peakLabel} <b title={chartSummary.time('cpu_used_pct')}>{chartSummary.peakCpu >= 0 ? `${chartSummary.peakCpu.toFixed(1)}%` : '—'}</b></span>
                </>
              )}
            </TrendPanel>

            <TrendPanel
              {...trendProps}
              title="物理网卡带宽（Mbps）"
              fullscreenTitle="物理网卡实时带宽（Mbps）"
              option={bwOpt}
            >
              {chartSummary.hasSeries && (
                <>
                  <span>TX <b>{chartSummary.curTxMbps?.toFixed(1) ?? '—'}</b></span>
                  <span>RX <b>{chartSummary.curRxMbps?.toFixed(1) ?? '—'}</b></span>
                  <span>{chartSummary.peakLabel} <b title={chartSummary.time(chartSummary.bwKey)}>{chartSummary.peakBwMbps >= 0 ? chartSummary.peakBwMbps.toFixed(1) : '—'}</b></span>
                </>
              )}
            </TrendPanel>

            <TrendPanel
              {...trendProps}
              title="内存使用率与系统负载"
              fullscreenTitle="内存使用率 (%) & 系统负载 (Load 1m / 5m)"
              option={memOpt}
            >
              {chartSummary.hasSeries && (
                <>
                  <span>RAM <b>{chartSummary.curMem !== null ? `${chartSummary.curMem.toFixed(1)}%` : '—'}</b></span>
                  <span>{chartSummary.peakLabel} <b title={chartSummary.time('mem_used_pct')}>{chartSummary.peakMem >= 0 ? `${chartSummary.peakMem.toFixed(1)}%` : '—'}</b></span>
                  {chartSummary.curLoad1 !== null && <span>Load 1m <b>{chartSummary.curLoad1.toFixed(2)}</b></span>}
                </>
              )}
            </TrendPanel>

            <TrendPanel
              {...trendProps}
              title="磁盘吞吐与忙时"
              fullscreenTitle="DiskIO 吞吐 (MB/s) & 忙时 (%util)"
              option={diskOpt}
              emptyText={hasDiskIO ? undefined : '当前平台或容器环境暂无可观测 DiskIO 数据'}
            >
              {hasDiskIO && chartSummary.hasSeries && (
                <>
                  <span>读 / 写 <b>{chartSummary.curDiskReadMBs?.toFixed(1) ?? '—'} / {chartSummary.curDiskWriteMBs?.toFixed(1) ?? '—'}</b> MB/s</span>
                  {chartSummary.peakDiskMBs !== null && (
                    <span>合计{chartSummary.peakLabel} <b title={chartSummary.time('disk_total_bps')}>{chartSummary.peakDiskMBs.toFixed(1)} MB/s</b></span>
                  )}
                  {chartSummary.peakDiskUtil >= 0 && (
                    <span>忙时{chartSummary.peakLabel} <b title={chartSummary.time('disk_io_util_pct')}>{chartSummary.peakDiskUtil.toFixed(0)}%</b></span>
                  )}
                </>
              )}
              <span data-no-num-anim="1">根设备 <code>{h.capabilities?.root_disk_device || 'auto'}</code></span>
            </TrendPanel>

            <TrendPanel
              {...trendProps}
              title="Socket 与 TCP 连接"
              fullscreenTitle="Socket & TCP 连接状态趋势"
              option={socketOpt}
              emptyText={hasSocketStats ? undefined : '当前平台暂无可观测 Socket 统计数据'}
            >
              {hasSocketStats && chartSummary.hasSeries && (
                <>
                  <span>Estab 末值 <b>{chartSummary.curEstab ?? '—'}</b></span>
                  {chartSummary.peakEstab >= 0 && (
                    <span>{chartSummary.peakLabel} <b title={chartSummary.time('tcp_estab')}>{chartSummary.peakEstab}</b></span>
                  )}
                </>
              )}
            </TrendPanel>

            <HostStorageSnapshot latest={lat} />
          </div>
        </div>
      )}

      {tab === 'exec' && (
        <section className="hm-card min-w-0 space-y-4 p-3.5 mobile:pb-24 md:p-5">
          <SectionHeader
            icon={<Terminal />}
            title="远程命令执行"
            actions={
              <span className="hidden items-center gap-2 text-xs text-[var(--hm-muted)] md:inline-flex">
                快捷键
                <kbd className="rounded-md border border-[var(--hm-border)] bg-[var(--hm-surface-2)] px-2 py-1 font-mono text-[var(--hm-text-secondary)]">⌘ / Ctrl + Enter</kbd>
              </span>
            }
          />
          <div className="grid min-w-0 grid-cols-1 items-end gap-3 text-xs text-[var(--hm-muted)] sm:grid-cols-2 md:grid-cols-[minmax(0,1.25fr)_minmax(0,1fr)_7rem_auto]">
            <div className="min-w-0">
              <span className="mb-1.5 block">执行环境</span>
              <SelectDropdown
                title="执行环境"
                size="md"
                value={execKind}
                onChange={(v) => setExecKind(v as 'shell' | 'python')}
                className="w-full"
                options={[
                  { value: 'shell', label: 'Shell (sh -s)' },
                  { value: 'python', label: 'Python 3 (python3 -u -)' },
                ]}
              />
            </div>
            <label className="min-w-0">
              <span className="mb-1.5 block">RunAs 用户</span>
              <input
                value={execRunAs}
                onChange={(e) => setExecRunAs(e.target.value)}
                placeholder="默认 root"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                className="hm-input h-10 w-full px-3 font-mono text-base md:text-[13px]"
              />
            </label>
            {!isMobile && (
              <>
                <label>
                  <span className="mb-1.5 block">超时（秒）</span>
                  <input
                    type="number"
                    min={5}
                    max={3600}
                    value={execTimeout}
                    onChange={(e) => setExecTimeout(Number(e.target.value))}
                    title="执行超时（秒）"
                    className="hm-input h-10 w-full px-3 font-mono text-[13px]"
                  />
                </label>
                <GlassButton
                  size="md"
                  material="tinted"
                  onClick={runExec}
                  disabled={running || !script.trim()}
                  title="快捷键：⌘+Enter / Ctrl+Enter"
                  iconPosition="start"
                  icon={<Play />}
                  className="hm-primary"
                >
                  {running ? '执行中...' : '立即执行'}
                </GlassButton>
              </>
            )}
          </div>

          <div className="grid grid-cols-2 items-center gap-2 text-xs md:flex md:flex-wrap">
            <span className="col-span-2 mr-1 text-[var(--hm-muted)]">常用只读排障</span>
            {EXEC_PRESETS.map((preset) => (
              <button
                key={preset.id}
                type="button"
                onClick={() => {
                  setExecKind('shell');
                  setScript(preset.script);
                }}
                className="hm-pill-btn min-h-9 min-w-0 whitespace-normal px-2 text-xs md:min-h-8 md:px-3"
              >
                {preset.label}
              </button>
            ))}
          </div>

          <textarea
            aria-label={execKind === 'shell' ? 'Shell 脚本' : 'Python 脚本'}
            aria-keyshortcuts="Meta+Enter Control+Enter"
            value={script}
            onChange={(e) => setScript(e.target.value)}
            onKeyDown={(e) => {
              if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                e.preventDefault();
                runExec();
              }
            }}
            rows={7}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            placeholder="输入 Shell 或 Python 脚本，按 ⌘+Enter / Ctrl+Enter 快捷执行..."
            className="hm-terminal w-full p-3.5 border font-mono text-base md:text-[13px] leading-relaxed outline-none focus-visible:ring-2 focus-visible:ring-[var(--hm-accent)]"
          />

          {lastRun && (
            <div className="space-y-2.5">
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--hm-muted)]">
                <span className="inline-flex flex-wrap items-center gap-2 break-all">
                  <span>Run ID: <code className="font-mono text-[var(--hm-text)]">{lastRun.id}</code></span>
                  <StatusPill tone={execStatusTone(lastRun.status)} dot pulse={lastRun.status === 'running' || lastRun.status === 'queued'}>
                    {lastRun.status}
                  </StatusPill>
                </span>
                <GlassButtonGroup material="clear" size="sm" aria-label="输出操作" className="shrink-0">
                  <GlassButtonGroupItem aria-pressed={wrapExecOutput} onClick={() => setWrapExecOutput((v) => !v)}>
                    <WrapText className={wrapExecOutput ? 'text-hm-accent' : undefined} />
                    <span className={wrapExecOutput ? 'text-hm-accent font-semibold' : undefined}>
                      {wrapExecOutput ? '已换行' : '自动换行'}
                    </span>
                  </GlassButtonGroupItem>
                  <GlassButtonGroupSeparator />
                  <GlassButtonGroupItem
                    onClick={() => {
                      const combined = (lastRun.attempts || [])
                        .map((att: any) => [att.stdout || '', att.stderr ? `\n[stderr]\n${att.stderr}` : ''].join(''))
                        .join('\n---\n');
                      handleCopy('exec-out', combined || '(无输出)', '已复制命令输出');
                    }}
                  >
                    {copied === 'exec-out' ? (
                      <Check className="text-hm-ok" />
                    ) : (
                      <Copy className="text-hm-accent" />
                    )}
                    <span className={copied === 'exec-out' ? 'text-hm-ok' : undefined}>
                      {copied === 'exec-out' ? '已复制' : '复制输出'}
                    </span>
                  </GlassButtonGroupItem>
                </GlassButtonGroup>
              </div>
              {lastRun.error && <div className="text-xs text-hm-error break-words">{lastRun.error}</div>}
              {(lastRun.attempts || []).map((att: any) => (
                <div key={att.id} className="space-y-1.5">
                  {att.truncated && (
                    <div className="text-xs text-hm-warn">提示：输出超过 512 KiB 上限，已截断显示。</div>
                  )}
                  <pre
                    className={`hm-terminal p-3.5 border text-xs font-mono leading-relaxed max-h-80 overflow-auto ${
                      wrapExecOutput ? 'whitespace-pre-wrap break-all' : 'whitespace-pre'
                    }`}
                  >
                    {att.stdout || '(无标准输出)'}
                  </pre>
                  {att.stderr && (
                    <div className="space-y-1">
                      <div className="text-xs font-mono uppercase tracking-wider text-hm-error">STDERR</div>
                      <pre
                        style={{ color: '#fda4af' }}
                        className={`hm-terminal p-3.5 border !border-hm-negative/40 text-xs font-mono leading-relaxed max-h-48 overflow-auto ${
                          wrapExecOutput ? 'whitespace-pre-wrap break-all' : 'whitespace-pre'
                        }`}
                      >
                        {att.stderr}
                      </pre>
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}

          {/* 移动端吸底超时 + 立即执行栏（配合 visualViewport 避让软键盘） */}
          {isMobile && (
            <MobileExecStickyBar
              timeout={execTimeout}
              onTimeoutChange={setExecTimeout}
              running={running}
              disabled={!script.trim()}
              onRun={runExec}
            />
          )}
        </section>
      )}

      {tab === 'manage' && (
        <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
          <div className="hm-card min-w-0 space-y-4 p-3.5 md:p-5">
            <SectionHeader
              icon={<KeyRound />}
              title="Agent 升级与安装"
              actions={
                <>
                  <GlassButton
                    size="sm"
                    material="clear"
                    tone="ok"
                    onClick={() => upgradeHostAgent(forceReinstall)}
                    disabled={upgrading || !detail.online}
                    title={forceReinstall ? '强制重新安装' : '升级节点'}
                    iconPosition="start"
                    icon={<ArrowUpCircle />}
                    className="w-full max-w-full !h-auto min-h-8 !whitespace-normal py-1.5 [overflow-wrap:anywhere] sm:w-auto"
                  >
                    {upgrading ? '正在升级' : forceReinstall ? `强制重装 ${serverVer}` : upgradeLabel}
                  </GlassButton>
                  <GlassButton
                    size="sm"
                    material="tinted"
                    onClick={issueInstallCmd}
                    disabled={issuingInstall}
                    iconPosition="start"
                    icon={<KeyRound />}
                    className="w-full sm:w-auto hm-primary"
                  >
                    {issuingInstall ? '签发中...' : '重新签发安装命令'}
                  </GlassButton>
                </>
              }
            />
            <div className="flex flex-wrap gap-x-4 gap-y-1.5 text-xs text-[var(--hm-muted)] [overflow-wrap:anywhere]">
              <span>Agent 版本：<b className="text-[var(--hm-text)]">{h.capabilities?.agent_version || '未知'}</b></span>
              {serverVer && <span>服务端版本：<b className="text-hm-accent">{serverVer}</b></span>}
              <span>平台：<b className="text-[var(--hm-text)]">{h.capabilities?.os || '—'}/{h.capabilities?.arch || '—'}</b></span>
            </div>

            {!installCmds ? (
              <div className="p-4 hm-card-subtle text-xs text-[var(--hm-muted)]">
                点击上方「重新签发安装命令」获取最新一次性安装与卸载指令（60 分钟内有效）。
              </div>
            ) : (
              <>
                <div className="space-y-1.5">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--hm-muted)]">
                    <span className="font-medium text-[var(--hm-text-secondary)]">安装命令（60 分钟有效）</span>
                    <GlassButtonGroup material="clear" size="sm" aria-label="安装命令操作" className="shrink-0">
                      <GlassButtonGroupItem aria-pressed={wrapInstallCmd} onClick={() => setWrapInstallCmd((v) => !v)}>
                        <WrapText className={wrapInstallCmd ? 'text-hm-accent' : undefined} />
                        <span className={wrapInstallCmd ? 'text-hm-accent font-semibold' : undefined}>
                          {wrapInstallCmd ? '已换行' : '自动换行'}
                        </span>
                      </GlassButtonGroupItem>
                      <GlassButtonGroupSeparator />
                      <GlassButtonGroupItem onClick={() => handleCopy('i', installCmds.linux_command, '已复制安装命令')}>
                        {copied === 'i' ? (
                          <Check className="text-hm-ok" />
                        ) : (
                          <Copy className="text-hm-accent" />
                        )}
                        <span className={copied === 'i' ? 'text-hm-ok' : undefined}>
                          {copied === 'i' ? '已复制' : '复制命令'}
                        </span>
                      </GlassButtonGroupItem>
                    </GlassButtonGroup>
                  </div>
                  <pre
                    style={{ color: '#7dd3fc' }}
                    className={`hm-terminal p-3.5 border text-xs font-mono overflow-x-auto select-all ${
                      wrapInstallCmd ? 'whitespace-pre-wrap break-all' : 'whitespace-pre'
                    }`}
                  >
                    {installCmds.linux_command}
                  </pre>
                </div>
                <div className="space-y-1.5">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--hm-muted)]">
                    <span className="font-medium text-[var(--hm-text-secondary)]">本地一键卸载命令</span>
                    <GlassButtonGroup material="clear" size="sm" aria-label="卸载命令操作" className="shrink-0">
                      <GlassButtonGroupItem aria-pressed={wrapUninstallCmd} onClick={() => setWrapUninstallCmd((v) => !v)}>
                        <WrapText className={wrapUninstallCmd ? 'text-hm-accent' : undefined} />
                        <span className={wrapUninstallCmd ? 'text-hm-accent font-semibold' : undefined}>
                          {wrapUninstallCmd ? '已换行' : '自动换行'}
                        </span>
                      </GlassButtonGroupItem>
                      <GlassButtonGroupSeparator />
                      <GlassButtonGroupItem onClick={() => handleCopy('u', installCmds.uninstall_command, '已复制卸载命令')}>
                        {copied === 'u' ? (
                          <Check className="text-hm-ok" />
                        ) : (
                          <Copy className="text-hm-error" />
                        )}
                        <span className={copied === 'u' ? 'text-hm-ok' : undefined}>
                          {copied === 'u' ? '已复制' : '复制卸载'}
                        </span>
                      </GlassButtonGroupItem>
                    </GlassButtonGroup>
                  </div>
                  <pre
                    style={{ color: '#fda4af' }}
                    className={`hm-terminal p-3.5 border text-xs font-mono overflow-x-auto select-all ${
                      wrapUninstallCmd ? 'whitespace-pre-wrap break-all' : 'whitespace-pre'
                    }`}
                  >
                    {installCmds.uninstall_command}
                  </pre>
                </div>
              </>
            )}

            <div className="pt-3 border-t border-[var(--hm-border)] flex flex-col sm:flex-row sm:flex-wrap gap-2">
              <GlassButton
                size="sm"
                onClick={togglePublic}
                iconPosition="start"
                icon={<Shield className="text-hm-ok" />}
                className="w-full max-w-full !h-auto min-h-8 !whitespace-normal py-1.5 sm:w-auto"
              >
                游客只读面板：{h.public?.visible ? '已公开（点击隐藏）' : '已隐藏（点击公开）'}
              </GlassButton>
              <GlassButton
                size="sm"
                onClick={openEditModal}
                iconPosition="start"
                icon={<Settings2 className="text-hm-accent" />}
                className="w-full sm:w-auto"
              >
                编辑端口 / 计费 / 分组
              </GlassButton>
            </div>
          </div>

          <div className="hm-card min-w-0 space-y-4 p-3.5 md:p-5">
            <SectionHeader
              icon={<HardDrive />}
              title="数据保留与维护操作"
            />

            <div className="hm-card-subtle p-3.5 space-y-3 text-xs">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <span className="font-semibold text-[var(--hm-text)]">本节点数据保留周期（留空继承全局默认）</span>
                  <div className="text-xs text-[var(--hm-muted)] mt-0.5">高频原始明细最多留存 14 天，长期聚合趋势按配置天数保留。</div>
                </div>
                {hostRetInfo && retentionFields.some(({ key }) => retentionDraft(hostRetInfo)[key]) ? (
                  <button
                    type="button"
                    disabled={hostRetSaving}
                    onClick={() => saveHostRetentionPolicy(resetRetention(retentionDraft(hostRetInfo)))}
                    className="hm-pill-btn h-7 px-2.5 text-xs"
                  >
                    恢复继承全局默认
                  </button>
                ) : null}
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                {retentionFields.map(({ key, label }) => {
                  const days = key === 'metrics' ? hostRetInfo?.default_metrics_keep_days || 180 : hostRetInfo?.default_network_keep_days || 365;
                  return (
                    <label key={key}>
                      <span className="block text-xs text-[var(--hm-muted)] mb-1">{label}保留（默认 {days} 天）</span>
                      <div className="flex items-center gap-1.5">
                        <input
                          id={`hm-host-${key}-keep`}
                          type="number" inputMode="numeric" min={1} max={3650}
                          value={hostRetention[key]}
                          placeholder={`默认 (${days})`}
                          onChange={e => setHostRetention({ ...hostRetention, [key]: e.target.value })}
                          className="hm-input min-w-0 w-full h-9 px-2.5 font-mono text-xs"
                        />
                        <span className="text-[var(--hm-muted)] shrink-0">天</span>
                      </div>
                    </label>
                  );
                })}
              </div>
              <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2 pt-1">
                <GlassButton
                  size="sm"
                  onClick={() => purgeMetrics(7)}
                  className="w-full sm:w-auto"
                >
                  清理 7 天前历史
                </GlassButton>
                <GlassButton
                  size="sm"
                  material="tinted"
                  disabled={hostRetSaving || !hostRetInfo}
                  onClick={() => saveHostRetentionPolicy(hostRetention)}
                  className="w-full sm:w-auto hm-primary"
                >
                  {hostRetSaving ? '保存中...' : '保存保留策略'}
                </GlassButton>
              </div>
            </div>

            {/* 独立危险操作：物理隔离不可逆破坏性操作，配合滑动确认防误触 */}
            <div className="rounded-[14px] border border-hm-negative/32 bg-hm-negative/[0.06] p-3.5 md:p-4 space-y-3">
              <div className="flex items-center gap-2 text-xs font-semibold text-hm-error">
                <AlertTriangle className="w-4 h-4 shrink-0" />
                <span>危险操作</span>
              </div>
              <div className="divide-y divide-hm-negative/18 space-y-3 text-xs">
                <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
                  <div className="min-w-0">
                    <div className="font-medium text-[var(--hm-text)]">清空本节点全部历史数据</div>
                    <div className="text-xs text-[var(--hm-muted)] mt-0.5">
                      永久删除该节点的全部监控与网络历史分片，操作不可恢复。
                    </div>
                  </div>
                  <GlassButton
                    size="sm"
                    material="clear"
                    tone="warn"
                    onClick={() => purgeMetrics(0)}
                    className="w-full sm:w-auto shrink-0"
                  >
                    清空历史数据
                  </GlassButton>
                </div>

                <div className="pt-3 flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
                  <div className="min-w-0">
                    <div className="font-medium text-[var(--hm-text)]">吊销证书并删除节点</div>
                    <div className="text-xs text-[var(--hm-muted)] mt-0.5">
                      立即吊销 mTLS 证书、断开 Agent 连接并彻底清除全部历史数据。
                    </div>
                  </div>
                  <GlassButton
                    size="sm"
                    material="clear"
                    tone="danger"
                    iconPosition="start"
                    icon={<Trash2 />}
                    onClick={handleDelete}
                    className="w-full sm:w-auto shrink-0"
                  >
                    吊销并删除节点
                  </GlassButton>
                </div>
              </div>
            </div>
          </div>

          <div className="min-w-0 lg:col-span-2">
            <DirectSSHConnectionsPanel hostId={h.id} />
          </div>
        </div>
      )}

      {/* 移动端便携节点操作菜单 Sheet */}
      <Sheet
        open={showMobileActions}
        onClose={() => setShowMobileActions(false)}
        variant="auto"
        desktop="none"
        title="节点操作"
        subtitle={h.name}
      >
        <div className="space-y-2 text-sm">

          <button
            type="button"
            onClick={() => {
              setShowMobileActions(false);
              openEditModal();
            }}
            className="w-full min-h-[48px] px-3.5 rounded-[14px] hm-card-subtle text-[var(--hm-text)] font-medium flex items-center justify-between gap-3 text-left active:bg-[var(--hm-surface-3)]"
          >
            <span className="inline-flex items-center gap-2.5">
              <Settings2 className="w-4 h-4 text-hm-accent shrink-0" />
              <span>编辑节点配置</span>
            </span>
            <ChevronRight className="w-4 h-4 text-[var(--hm-muted)] shrink-0" />
          </button>

          <button
            type="button"
            onClick={() => {
              setShowMobileActions(false);
              load();
            }}
            className="w-full min-h-[48px] px-3.5 rounded-[14px] hm-card-subtle text-[var(--hm-text)] font-medium flex items-center justify-between gap-3 text-left active:bg-[var(--hm-surface-3)]"
          >
            <span className="inline-flex items-center gap-2.5">
              <RefreshCw className="w-4 h-4 text-hm-accent shrink-0" />
              <span>刷新节点数据</span>
            </span>
            <ChevronRight className="w-4 h-4 text-[var(--hm-muted)] shrink-0" />
          </button>

          <button
            type="button"
            onClick={() => {
              setShowMobileActions(false);
              togglePublic();
            }}
            className="w-full min-h-[48px] px-3.5 rounded-[14px] hm-card-subtle text-[var(--hm-text)] font-medium flex items-center justify-between gap-3 text-left active:bg-[var(--hm-surface-3)]"
          >
            <span className="inline-flex items-center gap-2.5">
              <Shield className="w-4 h-4 text-hm-ok shrink-0" />
              <span>游客只读面板展示</span>
            </span>
            <StatusPill tone={h.public?.visible ? 'ok' : 'neutral'}>
              {h.public?.visible ? '已公开' : '已隐藏'}
            </StatusPill>
          </button>

          <button
            type="button"
            onClick={() => {
              setShowMobileActions(false);
              handleDelete();
            }}
            className="w-full min-h-[48px] px-3.5 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error font-medium flex items-center justify-between gap-3 text-left"
          >
            <span className="inline-flex items-center gap-2.5">
              <Trash2 className="w-4 h-4 shrink-0" />
              <span>吊销证书并删除节点</span>
            </span>
          </button>
        </div>
      </Sheet>

      {/* PATCH 语义「编辑节点配置」弹窗（移动端全屏 Sheet，桌面居中对话框） */}
      <Sheet
        open={showEdit && Boolean(editForm)}
        onClose={() => !editSaving && setShowEdit(false)}
        dismissible={!editSaving}
        closeOnBackdrop={false}
        variant="full"
        desktop="dialog"
        desktopMaxWidth="max-w-2xl"
        closeLabel="取消"
        title="编辑节点配置"
        subtitle={h.name}
        headerActions={
          <GlassButton
            type="submit"
            form="hm-host-edit-form"
            size="sm"
            material="tinted"
            disabled={editSaving}
            className="md:hidden hm-primary"
          >
            {editSaving ? '保存中...' : '保存'}
          </GlassButton>
        }
        footer={
          <div className="flex flex-col-reverse md:flex-row md:justify-end gap-2">
            <GlassButton
              size="sm"
              disabled={editSaving}
              onClick={() => setShowEdit(false)}
              className="hidden md:inline-flex"
            >
              取消
            </GlassButton>
            <GlassButton
              type="submit"
              form="hm-host-edit-form"
              size="sm"
              material="tinted"
              disabled={editSaving}
              className="w-full md:w-auto hm-primary"
            >
              {editSaving ? '保存中...' : '保存增量变更'}
            </GlassButton>
          </div>
        }
      >
        {editForm && (
          <form id="hm-host-edit-form" onSubmit={saveEditPatch} className="space-y-4 text-xs mobile:[&_input]:text-base">
            {editErr && (
              <div role="alert" className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error flex items-start gap-2">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                <span className="min-w-0 [overflow-wrap:anywhere]">{editErr}</span>
              </div>
            )}

            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div>
                <label htmlFor="hm-host-name" className="block text-[var(--hm-muted)] mb-1">节点名称 *</label>
                <input id="hm-host-name" required value={editForm.name} onChange={(e) => setEditForm({ ...editForm, name: e.target.value })} className="hm-input w-full h-10 px-3 text-xs" />
              </div>
              <div>
                <span className="block text-[var(--hm-muted)] mb-1">所属分组</span>
                <SelectDropdown
                  title="所属分组"
                  size="md"
                  className="w-full"
                  value={editForm.folder_id}
                  onChange={(v) => setEditForm({ ...editForm, folder_id: v })}
                  options={[
                    { value: '', label: '未分组' },
                    ...folders.map((f) => ({ value: f.id, label: f.name })),
                  ]}
                />
              </div>
              <div>
                <label htmlFor="hm-host-iata" className="block text-[var(--hm-muted)] mb-1">IATA 三字码</label>
                <input id="hm-host-iata" value={editForm.iata} onChange={(e) => setEditForm({ ...editForm, iata: e.target.value })} autoCapitalize="characters" autoCorrect="off" className="hm-input w-full h-10 px-3 uppercase font-mono text-xs" />
              </div>
              <div>
                <label htmlFor="hm-host-address" className="block text-[var(--hm-muted)] mb-1">公网域名 / IP</label>
                <input id="hm-host-address" value={editForm.address} onChange={(e) => setEditForm({ ...editForm, address: e.target.value })} autoCapitalize="none" autoCorrect="off" spellCheck={false} className="hm-input w-full h-10 px-3 font-mono text-xs" />
              </div>
              <div>
                <label htmlFor="hm-host-public-alias" className="block text-[var(--hm-muted)] mb-1">游客脱敏别名</label>
                <input id="hm-host-public-alias" value={editForm.public.public_alias} onChange={(e) => setEditForm({ ...editForm, public: { ...editForm.public, public_alias: e.target.value } })} placeholder="留空则按脱敏规则显示" className="hm-input w-full h-10 px-3 text-xs" />
              </div>
              <div className="sm:col-span-2">
                <label htmlFor="hm-host-notes" className="block text-[var(--hm-muted)] mb-1">备注</label>
                <input id="hm-host-notes" value={editForm.notes} onChange={(e) => setEditForm({ ...editForm, notes: e.target.value })} className="hm-input w-full h-10 px-3 text-xs" />
              </div>
            </div>

            {/* Profile 与模块开关（修复移动端 Profile 行溢出） */}
            <div className="p-3.5 hm-card-subtle space-y-3">
              <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2">
                <span className="font-semibold text-[var(--hm-text)]">运行档位 (Profile) 与模块开关</span>
                <SelectDropdown
                  title="运行档位"
                  value={editForm.profile}
                  className="w-full sm:w-auto sm:min-w-[150px]"
                  onChange={(p) => {
                    const mods = {
                      metrics: p !== 'ops-lite',
                      // hm:if network
                      net_probe: p !== 'ops-lite',
                      // hm:end
                      ops: p !== 'monitor-only',
                    };
                    setEditForm({ ...editForm, profile: p, modules: mods });
                  }}
                  options={[
                    { value: 'full', label: '标准模式' },
                    { value: 'ops-lite', label: '轻量运维' },
                    { value: 'monitor-only', label: '仅监控' },
                  ]}
                />
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5 pt-1">
                {[
                  { k: 'metrics', label: '主机指标采集' },
                  // hm:if network
                  { k: 'net_probe', label: '全球网络探测' },
                  // hm:end
                  { k: 'ops', label: '命令与传输执行器' },
                ].map((m) => (
                  <div key={m.k} className="flex items-center justify-between gap-2.5 px-3 py-2 rounded-[10px] bg-[var(--hm-surface)] border border-[var(--hm-border)] text-[var(--hm-text)]">
                    <span
                      onClick={() => setEditForm({ ...editForm, modules: { ...editForm.modules, [m.k]: !editForm.modules[m.k] } })}
                      className="cursor-pointer select-none"
                    >
                      {m.label}
                    </span>
                    <Switch
                      size="sm"
                      label=""
                      aria-label={`启用${m.label}`}
                      checked={!!editForm.modules[m.k]}
                      onChange={(checked) => setEditForm({ ...editForm, modules: { ...editForm.modules, [m.k]: checked } })}
                    />
                  </div>
                ))}
              </div>
            </div>

            {/* 账单周期、配额与计费网卡（统一 1x 计费） */}
            <div className="p-3.5 hm-card-subtle space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="font-semibold text-[var(--hm-text)]">账单周期、配额与计费网卡（1x）</div>
                <GlassButton
                  size="sm"
                  onClick={() => loadHostNICs(true)}
                  disabled={nicLoading || !detail.online || !h.modules?.ops}
                  iconPosition="start"
                  icon={<RefreshCw className={nicLoading ? 'animate-spin' : undefined} />}
                  title="在线探测本机全部网卡并识别默认主网卡"
                >
                  {nicLoading ? '探测中...' : '探测本机网卡'}
                </GlassButton>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                <div>
                  <span className="block text-xs text-[var(--hm-muted)] mb-1">账单周期</span>
                  <SelectDropdown
                    title="账单周期"
                    className="w-full"
                    value={editForm.billing.cycle}
                    onChange={(v) => setEditForm({ ...editForm, billing: { ...editForm.billing, cycle: v } })}
                    options={[
                      { value: 'monthly', label: 'monthly' },
                      { value: 'weekly', label: 'weekly' },
                      { value: 'rolling_30d', label: 'rolling_30d' },
                      { value: 'none', label: 'none' },
                    ]}
                  />
                </div>
                <div>
                  <label htmlFor="hm-host-billing-reset" className="block text-xs text-[var(--hm-muted)] mb-1">重置 UTC</label>
                  <input id="hm-host-billing-reset" value={editForm.billing.reset_schedule_utc} onChange={(e) => setEditForm({ ...editForm, billing: { ...editForm.billing, reset_schedule_utc: e.target.value } })} className="hm-input w-full h-10 md:h-8 px-2.5 font-mono text-xs" />
                </div>
                <div>
                  <label htmlFor="hm-host-quota" className="block text-xs text-[var(--hm-muted)] mb-1">配额 ({editForm.billing.use_binary_unit ? 'GiB' : 'GB'})</label>
                  <input id="hm-host-quota" type="number" inputMode="decimal" step="0.1" value={editForm.billing.quota_gb} onChange={(e) => setEditForm({ ...editForm, billing: { ...editForm.billing, quota_gb: e.target.value } })} className="hm-input w-full h-10 md:h-8 px-2.5 font-mono text-xs" />
                </div>
                <div>
                  <span className="block text-xs text-[var(--hm-muted)] mb-1">流量口径</span>
                  <SelectDropdown
                    title="流量口径"
                    className="w-full"
                    value={editForm.billing.billing_mode}
                    onChange={(v) => setEditForm({ ...editForm, billing: { ...editForm.billing, billing_mode: v } })}
                    options={[
                      { value: 'total', label: '双向合计' },
                      { value: 'tx_only', label: '仅 TX' },
                      { value: 'max_dir', label: '单向最大' },
                    ]}
                  />
                </div>
                <div>
                  <span className="block text-xs text-[var(--hm-muted)] mb-1">95th 口径</span>
                  <SelectDropdown
                    title="95th 口径"
                    className="w-full"
                    value={editForm.billing.p95_mode}
                    onChange={(v) => setEditForm({ ...editForm, billing: { ...editForm.billing, p95_mode: v } })}
                    options={[
                      { value: 'max_of_both', label: 'max(TX95, RX95)' },
                      { value: 'max_per_bucket', label: '每桶 max 再 95' },
                      { value: 'tx_only', label: '仅 TX 95th' },
                      { value: 'rx_only', label: '仅 RX 95th' },
                    ]}
                  />
                </div>
                <div className="flex items-center gap-2.5 pt-1 sm:pt-4 text-[var(--hm-text)] min-h-[36px]">
                  <Switch
                    size="sm"
                    label=""
                    aria-label="使用二进制 GiB (1024) 计费单位"
                    checked={!!editForm.billing.use_binary_unit}
                    onChange={(checked) => setEditForm({ ...editForm, billing: { ...editForm.billing, use_binary_unit: checked } })}
                  />
                  <span
                    onClick={() => setEditForm({ ...editForm, billing: { ...editForm.billing, use_binary_unit: !editForm.billing.use_binary_unit } })}
                    className="cursor-pointer select-none"
                  >
                    使用 GiB (1024)
                  </span>
                </div>
              </div>

              {/* 计费网卡选择器（自动主网卡 / 指定单张或多张网卡） */}
              <div className="pt-2.5 border-t border-[var(--hm-border)] space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs [overflow-wrap:anywhere]">
                  <span className="text-[var(--hm-muted)]">
                    计费网卡（默认自动识别，可指定接口）
                  </span>
                  <span className="font-mono text-hm-accent">
                    {(editForm.billing.include_nics || []).length === 0
                      ? '当前自动识别'
                      : `已选：${editForm.billing.include_nics.join(', ')}`}
                  </span>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <button
                    type="button"
                    aria-pressed={(editForm.billing.include_nics || []).length === 0}
                    onClick={() => setEditForm({ ...editForm, billing: { ...editForm.billing, include_nics: [] } })}
                    className={`hm-pill-btn h-7 mobile:min-h-[34px] px-2.5 text-xs ${
                      (editForm.billing.include_nics || []).length === 0 ? 'hm-pill-btn-active' : ''
                    }`}
                  >
                    自动识别（默认）
                  </button>
                  {Array.from(
                    new Set([
                      ...nicOptions.map((n) => n.name),
                      ...(editForm.billing.include_nics || []),
                    ])
                  ).map((nicName) => {
                    const info = nicOptions.find((x) => x.name === nicName);
                    const selected = (editForm.billing.include_nics || []).includes(nicName);
                    return (
                      <button
                        type="button"
                        key={nicName}
                        aria-pressed={selected}
                        onClick={() => {
                          const cur: string[] = editForm.billing.include_nics || [];
                          const next = selected ? cur.filter((x) => x !== nicName) : [...cur, nicName];
                          setEditForm({ ...editForm, billing: { ...editForm.billing, include_nics: next } });
                        }}
                        title={info?.addrs?.length ? `地址：${info.addrs.join(', ')}` : undefined}
                        className={`hm-pill-btn min-h-8 max-w-full mobile:min-h-9 px-2.5 text-xs font-mono ${
                          selected ? 'hm-pill-btn-active' : ''
                        }`}
                      >
                        <span className="min-w-0 whitespace-normal [overflow-wrap:anywhere]">{nicName}</span>
                        {info?.is_primary && (
                          <span className="text-xs px-1.5 py-0.5 leading-none rounded-full bg-hm-positive/18 text-hm-ok">主</span>
                        )}
                      </button>
                    );
                  })}
                </div>
                <div className="flex items-center gap-2">
                  <input
                    aria-label="手动添加网卡名"
                    value={customNicInput}
                    onChange={(e) => setCustomNicInput(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') {
                        e.preventDefault();
                        const v = customNicInput.trim();
                        if (v && !(editForm.billing.include_nics || []).includes(v)) {
                          setEditForm({
                            ...editForm,
                            billing: { ...editForm.billing, include_nics: [...(editForm.billing.include_nics || []), v] },
                          });
                        }
                        setCustomNicInput('');
                      }
                    }}
                    placeholder="手动添加网卡名（如 eth0、ens3）"
                    autoCapitalize="none"
                    autoCorrect="off"
                    className="hm-input flex-1 min-w-0 h-8 px-2.5 font-mono text-xs"
                  />
                  <GlassButton
                    size="sm"
                    onClick={() => {
                      const v = customNicInput.trim();
                      if (v && !(editForm.billing.include_nics || []).includes(v)) {
                        setEditForm({
                          ...editForm,
                          billing: { ...editForm.billing, include_nics: [...(editForm.billing.include_nics || []), v] },
                        });
                      }
                      setCustomNicInput('');
                    }}
                    className="shrink-0"
                  >
                    添加网卡
                  </GlassButton>
                </div>
              </div>
            </div>

            {/* 入站监听与 SSH */}
            <div className="p-3.5 hm-card-subtle space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-semibold text-[var(--hm-text)] flex items-center gap-1.5">
                  <Radio className="w-3.5 h-3.5 text-hm-accent" /> 入站监听与 SSH
                </span>
                <div className="flex items-center gap-2.5 text-[var(--hm-text)] min-h-[32px]">
                  <span
                    onClick={() => {
                      const next = !editForm.inbound.enabled;
                      setEditForm({
                        ...editForm,
                        inbound: {
                          ...editForm.inbound,
                          enabled: next,
                          ssh_enabled:
                            !next && !(Number(editForm.inbound.ssh_listen_port) > 0)
                              ? false
                              : editForm.inbound.ssh_enabled,
                        },
                      });
                    }}
                    className="cursor-pointer select-none"
                  >
                    开启入站监听
                  </span>
                  <Switch
                    size="sm"
                    label=""
                    aria-label="开启入站监听"
                    checked={!!editForm.inbound.enabled}
                    onChange={(checked) =>
                      setEditForm({
                        ...editForm,
                        inbound: {
                          ...editForm.inbound,
                          enabled: checked,
                          ssh_enabled:
                            !checked && !(Number(editForm.inbound.ssh_listen_port) > 0)
                              ? false
                              : editForm.inbound.ssh_enabled,
                        },
                      })
                    }
                  />
                </div>
              </div>

              {h.policy_allow_ops === true && h.policy_allow_inbound === false && (
                <div className="p-3 rounded-[12px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn flex flex-wrap items-center justify-between gap-2">
                  <span>当前节点禁止入站监听，请先开启入站。</span>
                  <GlassButton
                    size="sm"
                    material="clear"
                    tone="warn"
                    onClick={() => {
                      setShowEdit(false);
                      setShowMigratePolicy(true);
                    }}
                  >
                    开启入站监听
                  </GlassButton>
                </div>
              )}

              {editForm.inbound.enabled && (
                <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 gap-2.5 pt-1">
                  <div>
                    <label htmlFor="hm-host-inbound-port" className="block text-xs text-[var(--hm-muted)] mb-1">本机监听端口</label>
                    <input id="hm-host-inbound-port" type="number" inputMode="numeric" value={editForm.inbound.listen_port} onChange={(e) => setEditForm({ ...editForm, inbound: { ...editForm.inbound, listen_port: e.target.value, listen_addr: `:${e.target.value}` } })} className="hm-input min-w-0 w-full h-9 px-2.5 font-mono text-xs" />
                  </div>
                  <div>
                    <label htmlFor="hm-host-mapped-address" className="block text-xs text-[var(--hm-muted)] mb-1">映射地址</label>
                    <input id="hm-host-mapped-address" value={editForm.inbound.advertise_host} onChange={(e) => setEditForm({ ...editForm, inbound: { ...editForm.inbound, advertise_host: e.target.value } })} placeholder="留空用节点域名" autoCapitalize="none" autoCorrect="off" className="hm-input min-w-0 w-full h-9 px-2.5 font-mono text-xs" />
                  </div>
                  <div>
                    <label htmlFor="hm-host-mapped-port" className="block text-xs text-[var(--hm-muted)] mb-1">外网映射端口</label>
                    <input id="hm-host-mapped-port" type="number" inputMode="numeric" value={editForm.inbound.advertise_port} onChange={(e) => setEditForm({ ...editForm, inbound: { ...editForm.inbound, advertise_port: e.target.value } })} placeholder="0=同本机" className="hm-input min-w-0 w-full h-9 px-2.5 font-mono text-xs" />
                  </div>
                  <div className="col-span-full flex items-center justify-between gap-2 text-[var(--hm-text)] min-h-[34px] pt-1">
                    <span
                      onClick={() => setEditForm({ ...editForm, inbound: { ...editForm.inbound, relay_capable: !editForm.inbound.relay_capable } })}
                      className="cursor-pointer select-none"
                    >
                      允许作为中继节点
                    </span>
                    <Switch
                      size="sm"
                      label=""
                      aria-label="允许作为中继节点"
                      checked={!!editForm.inbound.relay_capable}
                      onChange={(checked) => setEditForm({ ...editForm, inbound: { ...editForm.inbound, relay_capable: checked } })}
                    />
                  </div>
                </div>
              )}

              {/* SSH 开关与高级配置 */}
              {(() => {
                const sshForbidden =
                  editForm.profile === 'monitor-only' || !editForm.modules.ops || h.policy_allow_ops === false;
                const needMigrate = h.policy_allow_ops === true && h.policy_allow_inbound === false;
                const sshDisabled = sshForbidden || needMigrate;
                const toggleSSH = (checked: boolean) => {
                  if (sshDisabled) return;
                  setEditForm({
                    ...editForm,
                    inbound: {
                      ...editForm.inbound,
                      enabled: checked ? true : editForm.inbound.enabled,
                      ssh_enabled: checked,
                    },
                  });
                };
                return (
                  <div className="pt-2.5 border-t border-[var(--hm-border)] space-y-2.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div
                        className={`flex items-center gap-2.5 min-h-[34px] ${
                          sshDisabled ? 'text-[var(--hm-muted)]' : 'text-[var(--hm-text)]'
                        }`}
                      >
                        <Switch
                          size="sm"
                          label=""
                          aria-label="开启直连 SSH"
                          disabled={sshDisabled}
                          checked={!sshDisabled && !!editForm.inbound.ssh_enabled}
                          onChange={toggleSSH}
                        />
                        <span
                          onClick={() => toggleSSH(!editForm.inbound.ssh_enabled)}
                          className={`inline-flex flex-wrap items-center gap-1.5 select-none ${
                            sshDisabled ? 'cursor-not-allowed' : 'cursor-pointer'
                          }`}
                        >
                          <Terminal className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                          <span className="font-medium">开启 SSH</span>
                          <span className="text-xs text-[var(--hm-muted)]">
                            {sshForbidden
                              ? '（仅监控节点不可用）'
                              : needMigrate
                                ? '（需先开启入站监听）'
                                : Number(editForm.inbound.ssh_listen_port) > 0
                                  ? `（独立端口 :${editForm.inbound.ssh_listen_port}）`
                                  : '（复用入站端口）'}
                          </span>
                        </span>
                      </div>
                      {!sshDisabled && editForm.inbound.ssh_enabled && (
                        <button
                          type="button"
                          aria-expanded={showSSHAdvanced}
                          onClick={() => setShowSSHAdvanced((v) => !v)}
                          className="hm-pill-btn h-7 px-2.5 text-xs !text-hm-accent"
                        >
                          {showSSHAdvanced ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}
                          高级选项
                        </button>
                      )}
                    </div>

                    {!sshDisabled && editForm.inbound.ssh_enabled && showSSHAdvanced && (
                      <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5 pt-1 pl-0 sm:pl-3">
                        <div>
                          <label htmlFor="hm-host-ssh-port" className="block text-xs text-[var(--hm-muted)] mb-1">独立 SSH 端口（0 复用入站）</label>
                          <input id="hm-host-ssh-port"
                            type="number"
                            inputMode="numeric"
                            min={0}
                            max={65535}
                            value={editForm.inbound.ssh_listen_port}
                            onChange={(e) =>
                              setEditForm({
                                ...editForm,
                                inbound: { ...editForm.inbound, ssh_listen_port: e.target.value },
                              })
                            }
                            placeholder="0=复用入站端口"
                            className="hm-input min-w-0 w-full h-9 px-2.5 font-mono text-xs"
                          />
                        </div>
                        <div>
                          <label htmlFor="hm-host-ssh-user" className="block text-xs text-[var(--hm-muted)] mb-1">登录账户（留空用全局默认）</label>
                          <input id="hm-host-ssh-user"
                            value={editForm.inbound.ssh_allowed_users_text}
                            onChange={(e) =>
                              setEditForm({
                                ...editForm,
                                inbound: { ...editForm.inbound, ssh_allowed_users_text: e.target.value },
                              })
                            }
                            placeholder="默认 root，多个逗号分隔"
                            autoCapitalize="none"
                            autoCorrect="off"
                            className="hm-input min-w-0 w-full h-9 px-2.5 font-mono text-xs"
                          />
                        </div>
                        <div>
                          <label htmlFor="hm-host-ssh-timeout" className="block text-xs text-[var(--hm-muted)] mb-1">断连超时（60~900 秒）</label>
                          <input id="hm-host-ssh-timeout"
                            type="number"
                            inputMode="numeric"
                            min={60}
                            max={900}
                            value={editForm.inbound.ssh_max_lease_sec}
                            onChange={(e) =>
                              setEditForm({
                                ...editForm,
                                inbound: { ...editForm.inbound, ssh_max_lease_sec: e.target.value },
                              })
                            }
                            className="hm-input min-w-0 w-full h-9 px-2.5 font-mono text-xs"
                          />
                        </div>
                        <div className="col-span-full flex items-center justify-between gap-2 text-[var(--hm-text)] pt-0.5 min-h-[34px]">
                          <span
                            onClick={() =>
                              setEditForm({
                                ...editForm,
                                inbound: { ...editForm.inbound, ssh_require_passkey: !editForm.inbound.ssh_require_passkey },
                              })
                            }
                            className="cursor-pointer select-none"
                          >
                            每次连接需通过 Passkey 验证
                          </span>
                          <Switch
                            size="sm"
                            label=""
                            aria-label="每次连接 SSH 需通过 Passkey 验证"
                            checked={!!editForm.inbound.ssh_require_passkey}
                            onChange={(checked) =>
                              setEditForm({
                                ...editForm,
                                inbound: { ...editForm.inbound, ssh_require_passkey: checked },
                              })
                            }
                          />
                        </div>
                      </div>
                    )}
                  </div>
                );
              })()}
            </div>
          </form>
        )}
      </Sheet>

      {/* 历史数据清理确认弹窗：清空全部历史分片启用 GlassSlideToConfirm 物理滑动确认防误触 */}
      <ConfirmGlassDialog
        open={Boolean(confirmPurgeTarget)}
        onOpenChange={(open) => {
          if (!open) setConfirmPurgeTarget(null);
        }}
        icon={
          <AlertTriangle
            className={
              confirmPurgeTarget?.days === 0
                ? 'text-hm-warn'
                : 'text-hm-error'
            }
          />
        }
        title={
          confirmPurgeTarget?.days === 0
            ? '清空全部历史数据'
            : `清理 ${confirmPurgeTarget?.days ?? 7} 天前历史数据`
        }
        description={
          confirmPurgeTarget
            ? confirmPurgeTarget.days === 0
              ? `高危操作：将永久清空节点「${confirmPurgeTarget.name}」的全部监控与网络历史分片，此操作不可恢复。`
              : `确认永久清理节点「${confirmPurgeTarget.name}」${confirmPurgeTarget.days} 天前的历史监控分片？此操作不可恢复。`
            : undefined
        }
        extraContent={
          confirmPurgeTarget ? (
            <div className="hm-card-subtle p-2.5 font-mono text-xs text-[var(--hm-text)] text-center [overflow-wrap:anywhere]">
              目标节点：{confirmPurgeTarget.name}
            </div>
          ) : undefined
        }
        slideToConfirm={confirmPurgeTarget?.days === 0}
        slideLabel="滑动以永久清空"
        slidePendingLabel="清空中…"
        slideSuccessLabel="已清空"
        slideColor="bg-hm-caution text-[#111318] dark:text-[#111318]"
        confirmVariant="solid"
        confirmLabel="确认清理"
        cancelLabel="取消"
        onConfirm={() => {
          if (confirmPurgeTarget) return executePurgeMetrics(confirmPurgeTarget);
          return undefined;
        }}
      />

      {/* 吊销证书并删除主机节点：启用 GlassSlideToConfirm 物理滑动确认防误触 */}
      <ConfirmGlassDialog
        open={Boolean(confirmDeleteTarget)}
        onOpenChange={(open) => {
          if (!open) setConfirmDeleteTarget(null);
        }}
        icon={<Trash2 className="text-hm-error" />}
        title="吊销证书并删除节点"
        description={
          confirmDeleteTarget
            ? `确定吊销 mTLS 证书、断开连接并彻底删除节点「${confirmDeleteTarget.name}」及其全部历史指标分片？此操作不可逆。`
            : undefined
        }
        extraContent={
          confirmDeleteTarget ? (
            <div className="hm-card-subtle p-2.5 font-mono text-xs text-hm-error text-center [overflow-wrap:anywhere]">
              目标节点：{confirmDeleteTarget.name}
            </div>
          ) : undefined
        }
        slideToConfirm
        slideLabel="滑动以彻底删除"
        slidePendingLabel="删除中…"
        slideSuccessLabel="已删除"
        slideColor="bg-hm-danger text-white"
        cancelLabel="取消"
        onConfirm={() => {
          if (confirmDeleteTarget) return executeDeleteHost(confirmDeleteTarget);
          return undefined;
        }}
      />

      {/* 一键本机策略迁移弹窗（针对 Ops=true && AllowInbound=false） */}
      {showMigratePolicy && (
        <DirectSSHMigratePolicyModal
          host={h}
          onClose={() => setShowMigratePolicy(false)}
          onMigrated={() => {
            setMsg('入站监听已开启，正在刷新节点状态...');
            setTimeout(() => {
              load();
              onUpdated?.();
            }, 1500);
          }}
        />
      )}
    </div>
  );
};
