import { retentionDraft, describeRetention } from '../utils/retention';
import React, { Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { lazyWithRetry as lazy } from '../components/ErrorBoundary';
import {
  Key, Shield, Globe, HardDrive, Copy, Check,
  FileText, Lock, ShieldCheck,
  AlertTriangle, Terminal, Search
} from 'lucide-react';
import { GlassButton, GlassInput } from '@/components/ui/GlassPrimitives';
// hm:if network
import { useNetworkSettings } from './settings/useNetworkSettings';
import { Route, MapPinned } from 'lucide-react';
import type { TargetSettings } from '../utils/chinaTargets';
// hm:end
// hm:if mcp
import { MCPClientConfig } from './settings/MCPClientConfig';
import { Plug } from 'lucide-react';
// hm:end

const LazyReauthPasswordDialog = lazy(() =>
  import('@/components/liquid-glass/glass-dialog').then((m) => ({
    default: ({
      open,
      value,
      onValueChange,
      onSettle,
    }: {
      open: boolean;
      value: string;
      onValueChange: (v: string) => void;
      onSettle: (pwd: string | null) => void;
    }) => (
      <m.GlassDialog
        open={open}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) onSettle(null);
        }}
      >
        <m.GlassDialogContent>
          <m.GlassDialogIcon>
            <Lock className="text-hm-accent" />
          </m.GlassDialogIcon>
          <m.GlassDialogTitle>重新验证管理员身份</m.GlassDialogTitle>
          <m.GlassDialogDescription>
            高危凭据变更需要验证当前管理员密码以继续。
          </m.GlassDialogDescription>
          <form
            className="flex flex-col gap-4"
            onSubmit={(e) => {
              e.preventDefault();
              if (!value) return;
              onSettle(value);
            }}
          >
            <GlassInput
              size="lg"
              type="password"
              required
              autoComplete="current-password"
              placeholder="请输入当前管理员密码"
              clearLabel="清空"
              value={value}
              onValueChange={onValueChange}
              className="w-full"
            />
            <m.GlassDialogFooter>
              <m.GlassDialogClose onClick={() => onSettle(null)}>取消</m.GlassDialogClose>
              <m.GlassDialogClose
                type="submit"
                variant="solid"
                disabled={!value}
              >
                验证并继续
              </m.GlassDialogClose>
            </m.GlassDialogFooter>
          </form>
        </m.GlassDialogContent>
      </m.GlassDialog>
    ),
  }))
);
import { StatusPill, ConfirmGlassDialog, notify, copyWithToast } from '../components/ui/GlassSurface';
import { useIsMobile } from '../hooks/useMediaQuery';
import { usePublicPortalSettings } from './settings/usePublicPortalSettings';
import { apiFetch, REVALIDATE, fmtBytes, fmtTime } from '../api';
import { isPasskeySupported, registerPasskey, reauthWithPasskey, reauthWithPassword, type ReauthAction } from '../webauthn';
import { SelectDropdown } from '../components/SelectDropdown';
import { SegmentedControl } from '../components/SegmentedControl';

const LazyDirectSSHSettingsTab = lazy(() => import('./settings/DirectSSHSettingsTab'));
const LazyAccessSecurityTab = lazy(() => import('./settings/AccessSecurityTab'));
const LazyPublicPortalSettingsTab = lazy(() => import('./settings/PublicPortalSettingsTab'));
const LazyStorageRetentionTab = lazy(() => import('./settings/StorageRetentionTab'));
// hm:if network
const LazyChinaTargetsPage = lazy(() => import('./settings/ChinaTargetsPage'));
const LazyNettraceSettingsTab = lazy(() => import('./settings/NettraceSettingsTab'));
// hm:end
const LazyAuditLogsTab = lazy(() => import('./settings/AuditLogsTab'));

const SettingsTabFallback: React.FC = () => (
  <div className="hm-card p-8 text-center text-xs text-[var(--hm-muted)]">正在加载设置模块…</div>
);
import {
  type DirectSSHSettings,
  detectNativeSSHTerminalSupport,
  getLaunchNativeTerminalPref,
  saveLaunchNativeTerminalPref,
  // hm:if webssh
  getWebSSHEnabledPref,
  isMobileTouchDevice,
  resolveDirectSSHLaunchAction,
  saveWebSSHEnabledPref,
  // hm:end
  validateSSHUsername,
} from '../utils/directSsh';

const tokenSection = { label: 'API Token', title: '创建 API Token', icon: Key };
// hm:if mcp
tokenSection.label = 'MCP';
tokenSection.title = '创建 MCP / API Token';
tokenSection.icon = Plug;
// hm:end

type SettingsTab =
  // hm:if network
  | 'nettrace'
  // hm:end
  | 'tokens' | 'ssh' | 'access' | 'public' | 'storage' | 'audit';

interface SettingsPageProps {
  // hm:if network
  initialChinaHost?: string;
  onChinaTargetsChange: (cfg: TargetSettings) => void;
  onAddProbeHost: () => void;
  // hm:end
  fleet: any;
  onRefreshFleet: () => void;
  onPreviewPublic: () => void;
}

interface SystemInfo {
  // hm:if mcp
  mcp_public_url?: string;
  // hm:end
  root_key_online?: boolean;
  version?: string;
}

export interface DangerConfirmState {
  title: string;
  description: string;
  confirmLabel: string;
  tone?: 'danger' | 'warning';
  confirmVariant?: 'solid' | 'destructive';
  slideToConfirm?: boolean;
  slideLabel?: string;
  onConfirm: () => Promise<void> | void;
}

export const SettingsPage: React.FC<SettingsPageProps> = ({ fleet, onRefreshFleet, onPreviewPublic,
  // hm:if network
  initialChinaHost, onChinaTargetsChange, onAddProbeHost,
  // hm:end
}) => {
  const isMobile = useIsMobile();
  const [tab, setTab] = useState<SettingsTab>(() => {
    // hm:if network
    if (initialChinaHost !== undefined) return 'nettrace';
    // hm:end
    return 'tokens';
  });
  // hm:if network
  const [networkSection, setNetworkSection] = useState<'global' | 'china'>(
    initialChinaHost === undefined ? 'global' : 'china',
  );
  // Mount the editor on first use and keep unsaved targets when switching sections.
  const [chinaOpened, setChinaOpened] = useState(initialChinaHost !== undefined);
  // hm:end
  const [activeAnchor, setActiveAnchor] = useState<string>(tab);
  const [confirmSheet, setConfirmSheet] = useState<DangerConfirmState | null>(null);
  const anchorScrollRef = useRef<HTMLDivElement>(null);
  const [msg, setMsg] = useState('');
  const [err, setErr] = useState('');
  const [copied, setCopied] = useState('');

  // 系统信息及根证书状态
  const [sysInfo, setSysInfo] = useState<SystemInfo | null>(null);

  // Token 管理（W-09 & O-02：默认 read_only、默认 90 天、可选 allowed_hosts）
  const [tokens, setTokens] = useState<any[]>([]);
  const [newTokName, setNewTokName] = useState('');
  const [newTokScope, setNewTokScope] = useState<'read_only' | 'ops_standard' | 'admin_full'>('read_only');
  const [newTokDays, setNewTokDays] = useState(90);
  const [newTokHosts, setNewTokHosts] = useState<string[]>([]);
  const [tokHostQuery, setTokHostQuery] = useState('');
  const [issuedPlain, setIssuedPlain] = useState('');
  const [tokBusy, setTokBusy] = useState(false);

  // 首次打开后保留访问策略草稿，切换标签或刷新 Passkey 不覆盖未保存的修改。
  const [accessOpened, setAccessOpened] = useState(false);

  const portal = usePublicPortalSettings(setErr, setMsg);
  const loadPortal = portal.load;

  // 主机公开字段和别名保留独立的逐行保存状态。
  const [hostPubLock, setHostPubLock] = useState<Record<string, boolean>>({});
  const hostPubLockRef = useRef<Record<string, boolean>>({});
  const [hostPubOptimistic, setHostPubOptimistic] = useState<Record<string, Record<string, boolean>>>({});
  const [hostPubSyncEpoch, setHostPubSyncEpoch] = useState<Record<string, number>>({});
  const [hostAliasDraft, setHostAliasDraft] = useState<Record<string, string>>({});

  // 存储治理 & 审计
  const [storageUsage, setStorageUsage] = useState<any>(null);
  const [storageRefreshing, setStorageRefreshing] = useState(false);
  const usageSeq = useRef(0);
  const [audits, setAudits] = useState<any[]>([]);
  const [auditQuery, setAuditQuery] = useState('');
  const [auditRefreshing, setAuditRefreshing] = useState(false);
  const [tabLoading, setTabLoading] = useState<Record<string, boolean>>({});
  const loadedTabsRef = useRef<Set<string>>(new Set());
  const sysInfoLoadedRef = useRef(false);

  // 改密与 Passkey
  const [oldPwd, setOldPwd] = useState('');
  const [newPwd, setNewPwd] = useState('');
  const [pwdSaving, setPwdSaving] = useState(false);
  const [passwordEnabled, setPasswordEnabled] = useState(true);
  const [passkeys, setPasskeys] = useState<Array<{ id: string; name: string; created_at: string; last_used_at?: string }>>([]);
  const [newPasskeyName, setNewPasskeyName] = useState('');
  const [passkeyBusy, setPasskeyBusy] = useState(false);

  // 数据保留策略（全局默认 + 逐节点两项覆写）
  const [retMetricsDays, setRetMetricsDays] = useState<string>('180');
  const [retNetworkDays, setRetNetworkDays] = useState<string>('365');
  const [retSaving, setRetSaving] = useState(false);
  const [retEnforcing, setRetEnforcing] = useState(false);
  const [hostRetDraft, setHostRetDraft] = useState<Record<string, { metrics: string; network: string }>>({});
  const [hostRetBusy, setHostRetBusy] = useState<Record<string, boolean>>({});

  // 直连 SSH 全局默认目标账户与原生终端唤起开关
  const [defaultSSHUser, setDefaultSSHUser] = useState('root');
  const [savedDefaultSSHUser, setSavedDefaultSSHUser] = useState('root');
  const [launchNativeTerminal, setLaunchNativeTerminal] = useState<boolean>(() => getLaunchNativeTerminalPref());
  const [sshSettingsUpdatedAt, setSshSettingsUpdatedAt] = useState('');
  const [sshSettingsSaving, setSshSettingsSaving] = useState(false);
  const [sshToggleSaving, setSshToggleSaving] = useState(false);
  const [sshNativeSyncEpoch, setSshNativeSyncEpoch] = useState(0);
  const nativeSSHSupport = useMemo(() => detectNativeSSHTerminalSupport(), []);
  // hm:if webssh
  const [webSSHEnabled, setWebSSHEnabled] = useState<boolean>(() => getWebSSHEnabledPref());
  const [sshWebSyncEpoch, setSshWebSyncEpoch] = useState(0);
  const isMobileSSHDevice = useMemo(() => isMobileTouchDevice(), []);
  const effectiveSSHAction = useMemo(
    () =>
      resolveDirectSSHLaunchAction({
        webSSHEnabled,
        launchNativeTerminal,
        nativeSupported: nativeSSHSupport.supported,
        isMobile: isMobileSSHDevice,
      }),
    [webSSHEnabled, launchNativeTerminal, nativeSSHSupport.supported, isMobileSSHDevice]
  );
  // hm:end

  const hosts: any[] = (fleet?.hosts || []).map((x: any) => x.host);
  // hm:if network
  const { load: loadNetworkSettings, props: networkProps } = useNetworkSettings(
    tab === 'nettrace' && networkSection === 'china', hosts, setErr, setMsg, setConfirmSheet,
  );
  // hm:end

  // 新 fleet 快照到达后，用服务端状态校准未锁定的主机公开项乐观态
  useEffect(() => {
    setHostPubOptimistic((prev) => {
      const keys = Object.keys(prev);
      if (keys.length === 0) return prev;
      let changed = false;
      const next: Record<string, Record<string, boolean>> = {};
      for (const hid of keys) {
        if (hostPubLockRef.current[hid]) {
          next[hid] = prev[hid];
        } else {
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [fleet]);

  // 按当前子 Tab 懒加载（避免进页同步发射 10 个 GET，含重型 storage/usage 与 audit）
  const loadTabData = useCallback(async (targetTab: typeof tab, force = false) => {
    const needSysInfo = force || !sysInfoLoadedRef.current;
    const needTab = force || !loadedTabsRef.current.has(targetTab);
    if (!needSysInfo && !needTab) return;

    setErr('');
    if (needTab) {
      setTabLoading((prev) => ({ ...prev, [targetTab]: true }));
      if (targetTab === 'storage') setStorageRefreshing(true);
      if (targetTab === 'audit') setAuditRefreshing(true);
    }

    const tasks: Array<Promise<void>> = [];
    const errors: any[] = [];
    const run = async (fn: () => Promise<void>) => {
      try {
        await fn();
      } catch (e) {
        errors.push(e);
      }
    };

    if (needSysInfo) {
      tasks.push(
        run(async () => {
          const info = await apiFetch<SystemInfo>('/api/v1/system/info', force ? REVALIDATE : undefined);
          setSysInfo(info || null);
          sysInfoLoadedRef.current = true;
        })
      );
    }

    if (needTab) {
      let tabSucceeded = false;
      if (targetTab === 'tokens') {
        tasks.push(
          run(async () => {
            const list = await apiFetch<any[]>('/api/v1/tokens');
            setTokens(list || []);
            tabSucceeded = true;
          })
        );
      } else if (targetTab === 'ssh') {
        tasks.push(
          run(async () => {
            const s = await apiFetch<DirectSSHSettings>('/api/v1/settings/direct-ssh');
            if (s) {
              const userVal = s.default_ssh_user || 'root';
              const nativeVal = s.launch_native_terminal !== false;
              setDefaultSSHUser(userVal);
              setSavedDefaultSSHUser(userVal);
              setLaunchNativeTerminal(nativeVal);
              saveLaunchNativeTerminalPref(nativeVal);
              // hm:if webssh
              const webVal = s.web_ssh_enabled !== false;
              setWebSSHEnabled(webVal);
              saveWebSSHEnabledPref(webVal);
              // hm:end
              setSshSettingsUpdatedAt(s.updated_at || '');
            }
            tabSucceeded = true;
          })
        );
      // hm:if network
      } else if (targetTab === 'nettrace') {
        tasks.push(run(async () => {
          await loadNetworkSettings();
          tabSucceeded = true;
        }));
      // hm:end
      } else if (targetTab === 'access') {
        setAccessOpened(true);
        tasks.push(
          run(async () => {
            const pk = await apiFetch<{ password_enabled: boolean; passkeys: any[] }>('/api/v1/auth/passkeys');
            setPasswordEnabled(pk?.password_enabled !== false);
            setPasskeys(pk?.passkeys || []);
            tabSucceeded = true;
          })
        );
      } else if (targetTab === 'public') {
        tasks.push(
          run(async () => {
            await loadPortal();
            tabSucceeded = true;
          })
        );
      } else if (targetTab === 'storage') {
        tasks.push(
          run(async () => {
            const seq = ++usageSeq.current;
            const su = await apiFetch<any>('/api/v1/storage/usage', REVALIDATE);
            if (seq !== usageSeq.current) return;
            setStorageUsage(su);
            const ret = su?.retention;
            if (ret) {
              setRetMetricsDays(String(ret.default_metrics_keep_days || 180));
              setRetNetworkDays(String(ret.default_network_keep_days || 365));
            }
            const drafts: Record<string, { metrics: string; network: string }> = {};
            for (const item of su?.hosts || []) {
              drafts[item.host_id] = retentionDraft(item);
            }
            setHostRetDraft(drafts);
            tabSucceeded = true;
          })
        );
      } else if (targetTab === 'audit') {
        tasks.push(
          run(async () => {
            const list = await apiFetch<any[]>('/api/v1/audit');
            setAudits(list || []);
            tabSucceeded = true;
          })
        );
      }

      await Promise.all(tasks);
      if (tabSucceeded && errors.length === 0) {
        loadedTabsRef.current.add(targetTab);
      }
      setTabLoading((prev) => ({ ...prev, [targetTab]: false }));
      if (targetTab === 'storage') setStorageRefreshing(false);
      if (targetTab === 'audit') setAuditRefreshing(false);
    } else {
      await Promise.all(tasks);
    }

    if (errors.length > 0) {
      setErr(`部分设置项加载失败：${errors[0]?.message || '请稍后重试'}`);
    }
  }, [
    loadPortal,
    // hm:if network
    loadNetworkSettings,
    // hm:end
  ]);

  const loadAll = useCallback(async () => {
    await loadTabData(tab, true);
  }, [loadTabData, tab]);

  // 只更新计数与磁盘快照，核算和后台刷新均保留尚未保存的保留期草稿。
  const refreshUsage = useCallback(async (recalculate = true) => {
    const seq = ++usageSeq.current;
    if (recalculate) {
      setErr('');
      setStorageRefreshing(true);
    }
    try {
      const path = recalculate ? '/api/v1/storage/usage?refresh=true' : '/api/v1/storage/usage';
      const data = await apiFetch(path, REVALIDATE);
      if (seq === usageSeq.current) setStorageUsage(data);
    } catch (ex: any) {
      if (seq === usageSeq.current) setErr(ex.message || '读取磁盘占用失败');
    } finally {
      if (recalculate) setStorageRefreshing(false);
    }
  }, []);

  useEffect(() => {
    if (tab === 'storage' && loadedTabsRef.current.has(tab)) {
      void refreshUsage(false);
      return;
    }
    void loadTabData(tab);
  }, [tab, loadTabData, refreshUsage]);

  useEffect(() => {
    if (tab !== 'storage' || storageRefreshing) return;
    const timer = window.setInterval(() => {
      if (!document.hidden && loadedTabsRef.current.has('storage')) void refreshUsage(false);
    }, 60_000);
    return () => window.clearInterval(timer);
  }, [tab, storageRefreshing, refreshUsage]);

  useEffect(() => {
    // 离开页面时清除一次性明文 Token
    return () => setIssuedPlain('');
  }, []);

  const handleCopy = async (k: string, text: string, label = '已复制到剪贴板') => {
    const ok = await copyWithToast(text, label);
    if (ok) {
      setCopied(k);
      setTimeout(() => setCopied(''), 2000);
    } else {
      setErr('当前环境剪贴板受限，请手动选中复制');
    }
  };

  const createToken = async (e: React.FormEvent) => {
    e.preventDefault();
    if (tokBusy) return;
    setErr('');
    setMsg('');
    const days = Math.max(1, Math.min(365, Number(newTokDays) || 90));
    setTokBusy(true);
    try {
      const res = await apiFetch<any>('/api/v1/tokens', {
        method: 'POST',
        idempotent: true,
        body: JSON.stringify({
          name: newTokName.trim(),
          scope: newTokScope,
          days,
          allowed_hosts: newTokHosts,
        }),
      });
      setIssuedPlain(res.token);
      setNewTokName('');
      setNewTokHosts([]);
      const okMsg = 'Token 创建成功，请立即复制保存（离开页面后不再显示）';
      setMsg(okMsg);
      notify.success('Token 创建成功', '请立即复制保存一次性明文凭证');
      loadAll();
    } catch (ex: any) {
      const m = ex.message || '签发 Token 失败';
      setErr(m);
      notify.error('签发 Token 失败', m);
    } finally {
      setTokBusy(false);
    }
  };

  const revokeToken = (tok: any) => {
    setConfirmSheet({
      title: `吊销 Token「${tok.name}」`,
      description: `确认立即吊销凭证（${tok.prefix}...）？吊销后所有使用该 Token 的客户端将立即失效，且无法恢复。`,
      confirmLabel: '确认吊销',
      slideToConfirm: true,
      slideLabel: '滑动以吊销 Token',
      tone: 'danger',
      onConfirm: async () => {
        setErr('');
        try {
          await apiFetch(`/api/v1/tokens/${tok.id}`, { method: 'DELETE' });
          const okMsg = `已吊销 Token「${tok.name}」`;
          setMsg(okMsg);
          notify.success(okMsg);
          loadAll();
        } catch (ex: any) {
          const m = ex.message || '吊销 Token 失败';
          setErr(m);
          notify.error('吊销失败', m);
          throw ex;
        }
      },
    });
  };

  const toggleNewTokHost = (hid: string) => {
    setNewTokHosts((prev) => (prev.includes(hid) ? prev.filter((x) => x !== hid) : [...prev, hid]));
  };

  const bumpHostPubSyncEpoch = (keys: string[]) => {
    if (keys.length === 0) return;
    setHostPubSyncEpoch((prev) => {
      const next = { ...prev };
      for (const k of keys) {
        next[k] = (next[k] || 0) + 1;
      }
      return next;
    });
  };

  // W-08: 仅发送最小 PATCH { public: ... } 并在请求期间锁定该行防快速连点回滚
  const updateHostPublicPatch = async (h: any, patchPub: Record<string, any>) => {
    if (hostPubLockRef.current[h.id]) return;
    const boolEntries = Object.entries(patchPub).filter(([, v]) => typeof v === 'boolean') as Array<[string, boolean]>;
    const prevOpt = hostPubOptimistic[h.id];
    hostPubLockRef.current[h.id] = true;
    setHostPubLock((prev) => ({ ...prev, [h.id]: true }));
    if (boolEntries.length > 0) {
      setHostPubOptimistic((prev) => ({
        ...prev,
        [h.id]: {
          ...(prev[h.id] || {}),
          ...Object.fromEntries(boolEntries),
        },
      }));
    }
    setErr('');
    try {
      const pub = { ...(h.public || {}), ...(prevOpt || {}), ...patchPub };
      const saved = await apiFetch<any>(`/api/v1/hosts/${h.id}`, {
        method: 'PUT',
        body: JSON.stringify({ public: pub }),
      });
      const serverPub = saved?.public || saved?.host?.public;
      if (boolEntries.length > 0 && serverPub) {
        setHostPubOptimistic((prev) => ({
          ...prev,
          [h.id]: {
            ...(prev[h.id] || {}),
            ...Object.fromEntries(boolEntries.map(([k]) => [k, Boolean(serverPub[k])])),
          },
        }));
      }
      await onRefreshFleet();
    } catch (ex: any) {
      if (boolEntries.length > 0) {
        setHostPubOptimistic((prev) => {
          const next = { ...prev };
          if (prevOpt) {
            next[h.id] = prevOpt;
          } else {
            delete next[h.id];
          }
          return next;
        });
        bumpHostPubSyncEpoch(boolEntries.map(([k]) => `${h.id}:${k}`));
      }
      const m = ex.message || '更新主机公开选项失败';
      setErr(m);
      notify.error('更新失败', m);
    } finally {
      delete hostPubLockRef.current[h.id];
      setHostPubLock((prev) => ({ ...prev, [h.id]: false }));
    }
  };

  const purgeHostMetrics = (hostId: string, days: number, hostName?: string) => {
    const label = hostName || hostId;
    setConfirmSheet({
      title: days === 0 ? `清空节点「${label}」历史数据` : `清理节点「${label}」${days} 天前数据`,
      description:
        days === 0
          ? `确认永久清空节点「${label}」的全部历史监控与网络数据？此操作不可恢复。`
          : `确认永久清理节点「${label}」${days} 天前的历史数据？此操作不可恢复。`,
      confirmLabel: days === 0 ? '永久清空' : `清理 ${days} 天前`,
      confirmVariant: 'solid',
      slideToConfirm: days === 0,
      slideLabel: days === 0 ? '滑动以永久清空' : undefined,
      tone: 'danger',
      onConfirm: async () => {
        setErr('');
        setMsg('');
        try {
          const q = days === 0 ? '?purge_all=true' : `?older_than_days=${days}`;
          const res = await apiFetch<any>(`/api/v1/hosts/${hostId}/metrics${q}`, { method: 'DELETE' });
          const okMsg = `数据清理完成：释放 ${fmtBytes(res.reclaimed_bytes)}（移除 ${res.removed_files} 个分片文件）`;
          setMsg(okMsg);
          notify.success('数据清理完成', okMsg);
          await refreshUsage();
        } catch (ex: any) {
          const m = ex.message || '清理历史数据失败';
          setErr(m);
          notify.error('清理失败', m);
          throw ex;
        }
      },
    });
  };

  const saveGlobalRetention = async (e: React.FormEvent) => {
    e.preventDefault();
    if (retSaving) return;
    const mDays = Number(retMetricsDays);
    const nDays = Number(retNetworkDays);
    if (!Number.isInteger(mDays) || mDays < 1 || mDays > 3650) {
      setErr('节点监控默认保留天数须为 1~3650 之间的整数');
      return;
    }
    if (!Number.isInteger(nDays) || nDays < 1 || nDays > 3650) {
      setErr('网络数据默认保留天数须为 1~3650 之间的整数');
      return;
    }
    setRetSaving(true);
    setErr('');
    setMsg('');
    try {
      await apiFetch('/api/v1/storage/retention', {
        method: 'PUT',
        body: JSON.stringify({
          default_metrics_keep_days: mDays,
          default_network_keep_days: nDays,
        }),
      });
      const okMsg = `全局数据保留策略已保存（${describeRetention(mDays, nDays)}）`;
      setMsg(okMsg);
      notify.success('全局保留策略已保存', okMsg);
      await loadAll();
    } catch (ex: any) {
      const m = ex.message || '保存全局保留策略失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setRetSaving(false);
    }
  };

  const saveHostRetention = async (hostId: string, metricsRaw: string, networkRaw: string) => {
    const mTrim = metricsRaw.trim();
    const nTrim = networkRaw.trim();
    const mDays = mTrim === '' ? 0 : Number(mTrim);
    const nDays = nTrim === '' ? 0 : Number(nTrim);
    if (!Number.isInteger(mDays) || mDays < 0 || mDays > 3650) {
      setErr('节点监控保留天数须为 0~3650 之间的整数（留空表示继承全局默认）');
      return;
    }
    if (!Number.isInteger(nDays) || nDays < 0 || nDays > 3650) {
      setErr('网络数据保留天数须为 0~3650 之间的整数（留空表示继承全局默认）');
      return;
    }
    setHostRetBusy((prev) => ({ ...prev, [hostId]: true }));
    setErr('');
    setMsg('');
    try {
      await apiFetch(`/api/v1/storage/retention/hosts/${hostId}`, {
        method: 'PUT',
        body: JSON.stringify({
          metrics_keep_days: mDays,
          network_keep_days: nDays,
        }),
      });
      const okMsg = `节点保留策略已保存（${describeRetention(mDays, nDays)}）`;
      setMsg(okMsg);
      notify.success('节点保留策略已保存', okMsg);
      await loadAll();
    } catch (ex: any) {
      const m = ex.message || '保存节点保留策略失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setHostRetBusy((prev) => ({ ...prev, [hostId]: false }));
    }
  };

  const enforceRetentionNow = () => {
    setConfirmSheet({
      title: '立即执行超期数据回收',
      description: '确认按当前全局及各节点保留策略，立即回收所有已超期的历史监控与网络数据分片？',
      confirmLabel: '立即回收',
      tone: 'warning',
      onConfirm: async () => {
        setRetEnforcing(true);
        setErr('');
        setMsg('');
        try {
          const res = await apiFetch<any>('/api/v1/storage/retention/enforce', { method: 'POST' });
          const okMsg = `超期数据回收完成：释放 ${fmtBytes(res.reclaimed_bytes)}（移除 ${res.removed_files} 个过期分片）`;
          setMsg(okMsg);
          notify.success('超期数据回收完成', okMsg);
          await refreshUsage();
        } catch (ex: any) {
          const m = ex.message || '执行过期数据回收失败';
          setErr(m);
          notify.error('回收失败', m);
          throw ex;
        } finally {
          setRetEnforcing(false);
        }
      },
    });
  };

  const [reauthPwdOpen, setReauthPwdOpen] = useState(false);
  const [reauthPwdValue, setReauthPwdValue] = useState('');
  const reauthPwdResolverRef = useRef<((pwd: string | null) => void) | null>(null);

  const requestReauthPassword = (): Promise<string | null> => {
    if (reauthPwdResolverRef.current) {
      reauthPwdResolverRef.current(null);
      reauthPwdResolverRef.current = null;
    }
    setReauthPwdValue('');
    setReauthPwdOpen(true);
    return new Promise<string | null>((resolve) => {
      reauthPwdResolverRef.current = resolve;
    });
  };

  const settleReauthPassword = (result: string | null) => {
    setReauthPwdOpen(false);
    setReauthPwdValue('');
    const resolver = reauthPwdResolverRef.current;
    reauthPwdResolverRef.current = null;
    resolver?.(result);
  };

  useEffect(() => {
    return () => {
      if (reauthPwdResolverRef.current) {
        reauthPwdResolverRef.current(null);
        reauthPwdResolverRef.current = null;
      }
    };
  }, []);

  // 高危凭据变更近期重新认证闭环（P1-05 / G8）：
  // 收到后端 reauth_required (403) 时，自动引导管理员通过 Passkey UV（纯 Passkey 或已绑定）或当前密码完成二次确认，并重试原动作一次。
  const runWithReauth = async <T,>(action: ReauthAction, fn: () => Promise<T>): Promise<T> => {
    try {
      return await fn();
    } catch (ex: any) {
      if (ex?.code !== 'reauth_required') {
        throw ex;
      }
      const preferPasskey = !passwordEnabled || action === 'enable_password' || (passkeys.length > 0 && isPasskeySupported());
      if (preferPasskey && passkeys.length > 0 && isPasskeySupported()) {
        await reauthWithPasskey(action);
      } else if (passwordEnabled && action !== 'enable_password') {
        const pwd = await requestReauthPassword();
        if (!pwd) {
          throw new Error('已取消重新认证');
        }
        await reauthWithPassword(action, pwd);
      } else {
        throw new Error('需要通过已绑定的 Passkey 完成重新认证后才可执行此操作');
      }
      return await fn();
    }
  };

  const changePassword = async (e: React.FormEvent) => {
    e.preventDefault();
    if (pwdSaving) return;
    setPwdSaving(true);
    setErr('');
    setMsg('');
    try {
      const submit = () =>
        apiFetch('/api/v1/auth/password', {
          method: 'POST',
          body: JSON.stringify({ current_password: oldPwd, new_password: newPwd }),
        });
      if (!passwordEnabled) {
        await runWithReauth('enable_password', submit);
      } else {
        await submit();
      }
      setOldPwd('');
      setNewPwd('');
      const okMsg = passwordEnabled ? '管理员密码修改成功，所有会话已吊销，请重新登录' : '管理员密码已重新启用，请重新登录';
      setMsg(okMsg);
      notify.success('密码已更新', okMsg);
      setTimeout(() => window.location.reload(), 1200);
    } catch (ex: any) {
      const m = ex.message || '修改密码失败';
      setErr(m);
      notify.error('修改密码失败', m);
    } finally {
      setPwdSaving(false);
    }
  };

  const handleAddPasskey = async () => {
    if (passkeyBusy) return;
    setErr('');
    setMsg('');
    setPasskeyBusy(true);
    try {
      const created = await runWithReauth('passkey_register', () => registerPasskey(newPasskeyName));
      setNewPasskeyName('');
      const okMsg = `已绑定 Passkey「${created.name}」`;
      setMsg(okMsg);
      notify.success(okMsg);
      await loadAll();
    } catch (ex: any) {
      const m = ex.message || '绑定 Passkey 失败';
      setErr(m);
      notify.error('绑定失败', m);
    } finally {
      setPasskeyBusy(false);
    }
  };

  const handleDeletePasskey = (pk: { id: string; name: string }) => {
    setConfirmSheet({
      title: `移除 Passkey「${pk.name}」`,
      description: `确认从当前管理员账号移除 Passkey「${pk.name}」？移除后该设备将无法免密登录。`,
      confirmLabel: '确认移除',
      slideToConfirm: true,
      slideLabel: '滑动以撤销 Passkey',
      tone: 'danger',
      onConfirm: async () => {
        setErr('');
        setMsg('');
        try {
          await runWithReauth('passkey_delete', () => apiFetch(`/api/v1/auth/passkeys/${pk.id}`, { method: 'DELETE' }));
          const okMsg = `已移除 Passkey「${pk.name}」`;
          setMsg(okMsg);
          notify.success(okMsg);
          await loadAll();
        } catch (ex: any) {
          const m = ex.message || '移除 Passkey 失败';
          setErr(m);
          notify.error('移除失败', m);
          throw ex;
        }
      },
    });
  };

  const handleDisablePassword = () => {
    if (passkeys.length === 0) {
      const m = '请先至少绑定一个 Passkey 后再删除密码';
      setErr(m);
      notify.warning('无法删除密码', m);
      return;
    }
    setConfirmSheet({
      title: '删除管理员密码并关闭密码登录',
      description: '此后将仅允许使用已绑定的 Passkey 登录（如需恢复，可通过 Passkey 登录后重新设置，或在宿主机执行 CLI 重置）。',
      confirmLabel: '确认删除密码',
      slideToConfirm: true,
      slideLabel: '滑动以禁用密码登录',
      tone: 'danger',
      onConfirm: async () => {
        setErr('');
        setMsg('');
        try {
          await runWithReauth('disable_password', () => apiFetch('/api/v1/auth/password', { method: 'DELETE' }));
          setPasswordEnabled(false);
          const okMsg = '已删除管理员密码，当前仅支持 Passkey 登录';
          setMsg(okMsg);
          notify.success('已关闭密码登录', okMsg);
          await loadAll();
        } catch (ex: any) {
          const m = ex.message || '删除密码失败';
          setErr(m);
          notify.error('删除密码失败', m);
          throw ex;
        }
      },
    });
  };

  const saveDirectSSHSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    if (sshSettingsSaving) return;
    const u = defaultSSHUser.trim() || 'root';
    if (!validateSSHUsername(u)) {
      setErr('全局默认 SSH 目标账户名格式非法（仅允许小写字母、数字、下划线或短横线）');
      return;
    }
    setSshSettingsSaving(true);
    setErr('');
    setMsg('');
    try {
      const saved = await apiFetch<DirectSSHSettings>('/api/v1/settings/direct-ssh', {
        method: 'PUT',
        body: JSON.stringify({
          default_ssh_user: u,
          launch_native_terminal: launchNativeTerminal,
          // hm:if webssh
          web_ssh_enabled: webSSHEnabled,
          // hm:end
        }),
      });
      const nextUser = saved?.default_ssh_user || u;
      const nextNative = saved?.launch_native_terminal !== false;
      setDefaultSSHUser(nextUser);
      setSavedDefaultSSHUser(nextUser);
      setLaunchNativeTerminal(nextNative);
      saveLaunchNativeTerminalPref(nextNative);
      // hm:if webssh
      const nextWeb = saved?.web_ssh_enabled !== false;
      setWebSSHEnabled(nextWeb);
      saveWebSSHEnabledPref(nextWeb);
      // hm:end
      setSshSettingsUpdatedAt(saved?.updated_at || '');
      const okMsg = `默认 SSH 登录账户已更新为 ${nextUser}`;
      setMsg(okMsg);
      notify.success('SSH 设置已保存', okMsg);
    } catch (ex: any) {
      const m = ex?.message || '保存 SSH 设置失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setSshSettingsSaving(false);
    }
  };

  const toggleLaunchNativeTerminal = async (checked: boolean) => {
    if (sshToggleSaving || sshSettingsSaving) return;
    const prev = launchNativeTerminal;
    const candidateUser = defaultSSHUser.trim();
    const userToPersist = validateSSHUsername(candidateUser) ? candidateUser : savedDefaultSSHUser || 'root';
    setLaunchNativeTerminal(checked);
    saveLaunchNativeTerminalPref(checked);
    setSshToggleSaving(true);
    setErr('');
    setMsg('');
    try {
      const saved = await apiFetch<DirectSSHSettings>('/api/v1/settings/direct-ssh', {
        method: 'PUT',
        body: JSON.stringify({
          default_ssh_user: userToPersist,
          launch_native_terminal: checked,
          // hm:if webssh
          web_ssh_enabled: webSSHEnabled,
          // hm:end
        }),
      });
      const nextNative = saved?.launch_native_terminal !== false;
      setLaunchNativeTerminal(nextNative);
      saveLaunchNativeTerminalPref(nextNative);
      if (saved?.default_ssh_user) {
        setSavedDefaultSSHUser(saved.default_ssh_user);
      }
      setSshSettingsUpdatedAt(saved?.updated_at || '');
      const okMsg = nextNative
        ? '已开启「在支持的系统上直接唤起系统终端」'
        // hm:if webssh
        : webSSHEnabled
          ? '已关闭系统终端唤起，点击 SSH 将直接使用内置 WebSSH'
        // hm:end
          : '已关闭系统终端唤起，点击 SSH 将统一复制命令';
      setMsg(okMsg);
      notify.success('终端唤起设置已更新', okMsg);
    } catch (ex: any) {
      setLaunchNativeTerminal(prev);
      saveLaunchNativeTerminalPref(prev);
      setSshNativeSyncEpoch((n) => n + 1);
      const m = ex?.message || '保存终端唤起设置失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setSshToggleSaving(false);
    }
  };

  // hm:if webssh
  const toggleWebSSHEnabled = async (checked: boolean) => {
    if (sshToggleSaving || sshSettingsSaving) return;
    const prev = webSSHEnabled;
    const candidateUser = defaultSSHUser.trim();
    const userToPersist = validateSSHUsername(candidateUser) ? candidateUser : savedDefaultSSHUser || 'root';
    setWebSSHEnabled(checked);
    saveWebSSHEnabledPref(checked);
    setSshToggleSaving(true);
    setErr('');
    setMsg('');
    try {
      const saved = await apiFetch<DirectSSHSettings>('/api/v1/settings/direct-ssh', {
        method: 'PUT',
        body: JSON.stringify({
          default_ssh_user: userToPersist,
          launch_native_terminal: launchNativeTerminal,
          web_ssh_enabled: checked,
        }),
      });
      const nextWeb = saved?.web_ssh_enabled !== false;
      setWebSSHEnabled(nextWeb);
      saveWebSSHEnabledPref(nextWeb);
      if (saved?.default_ssh_user) {
        setSavedDefaultSSHUser(saved.default_ssh_user);
      }
      setSshSettingsUpdatedAt(saved?.updated_at || '');
      const okMsg = nextWeb
        ? '已启用内置 WebSSH（含 SFTP）'
        : '已关闭内置 WebSSH，活跃的网页终端会话已同步断开';
      setMsg(okMsg);
      notify.success('WebSSH 设置已更新', okMsg);
    } catch (ex: any) {
      setWebSSHEnabled(prev);
      saveWebSSHEnabledPref(prev);
      setSshWebSyncEpoch((n) => n + 1);
      const m = ex?.message || '保存 WebSSH 设置失败';
      setErr(m);
      notify.error('保存失败', m);
    } finally {
      setSshToggleSaving(false);
    }
  };
  // hm:end

  const renderRootCAStatus = () => {
    if (!sysInfo || typeof sysInfo.root_key_online !== 'boolean') return null;
    const online = sysInfo.root_key_online;
    return (
      <div className={`p-3 rounded-xl border text-xs flex flex-wrap items-center justify-between gap-2 ${
        online
          ? 'bg-hm-caution/12 border-hm-caution/30 text-hm-warn'
          : 'bg-hm-positive/12 border-hm-positive/28 text-hm-ok'
      }`}>
        <div className="flex items-center gap-2">
          <ShieldCheck className="w-4 h-4 shrink-0" />
          <div className="flex items-center gap-1.5">
            <span className="font-semibold">根证书私钥</span>
            <span>{online ? '在线' : '已离线'}</span>
          </div>
        </div>
        {sysInfo.version && (
          <StatusPill tone={online ? 'warn' : 'ok'} className="font-mono text-[10.5px] lg:hidden">
            HostMoon v{sysInfo.version}
          </StatusPill>
        )}
      </div>
    );
  };

  const filteredTokHosts = useMemo(() => {
    const q = tokHostQuery.trim().toLowerCase();
    if (!q) return hosts;
    return hosts.filter((h) =>
      `${h.name || ''} ${h.iata || ''} ${h.region || ''} ${h.id || ''}`.toLowerCase().includes(q)
    );
  }, [hosts, tokHostQuery]);

  const filteredAudits = useMemo(() => {
    const q = auditQuery.trim().toLowerCase();
    if (!q) return audits;
    return audits.filter((a) =>
      `${a.actor || ''} ${a.source_ip || ''} ${a.action || ''} ${a.resource || ''} ${a.detail || ''}`
        .toLowerCase()
        .includes(q)
    );
  }, [audits, auditQuery]);

  const refreshAudits = async () => {
    if (auditRefreshing) return;
    setAuditRefreshing(true);
    setErr('');
    try {
      const list = await apiFetch<any[]>('/api/v1/audit');
      setAudits(list || []);
      loadedTabsRef.current.add('audit');
    } catch (ex: any) {
      const m = ex.message || '刷新安全审计日志失败';
      setErr(m);
      notify.error('刷新审计日志失败', m);
    } finally {
      setAuditRefreshing(false);
    }
  };

  const activeTokenCount = useMemo(
    () =>
      tokens.filter(
        (t) => !t.revoked && (!t.expires_at || new Date(t.expires_at).getTime() >= Date.now())
      ).length,
    [tokens]
  );

  const desktopNavGroups: Array<{
    title: string;
    items: Array<{ id: typeof tab; label: string; icon: React.ReactNode; badge?: number }>;
  }> = [
    {
      title: '集成与连接',
      items: [
        { id: 'tokens', label: tokenSection.label, icon: <tokenSection.icon className="w-4 h-4 shrink-0" />, badge: activeTokenCount || undefined },
        { id: 'ssh', label: 'SSH', icon: <Terminal className="w-4 h-4 shrink-0" /> },
        // hm:if network
        { id: 'nettrace', label: '网络与路由', icon: <Route className="w-4 h-4 shrink-0" /> },
        // hm:end
      ],
    },
    {
      title: '安全与展示',
      items: [
        { id: 'access', label: '访问安全策略', icon: <Shield className="w-4 h-4 shrink-0" /> },
        { id: 'public', label: '游客面板自定义', icon: <Globe className="w-4 h-4 shrink-0" /> },
        { id: 'audit', label: '安全审计', icon: <FileText className="w-4 h-4 shrink-0" />, badge: audits.length || undefined },
      ],
    },
    {
      title: '数据治理',
      items: [
        { id: 'storage', label: '存储治理与备份', icon: <HardDrive className="w-4 h-4 shrink-0" /> },
      ],
    },
  ];

  const currentNavMeta = useMemo(() => {
    for (const g of desktopNavGroups) {
      const hit = g.items.find((it) => it.id === tab);
      if (hit) return { group: g.title, label: hit.label };
    }
    return { group: '系统设置', label: '' };
  }, [tab, activeTokenCount, audits.length]);

  const mobileAnchors: Array<{
    id: string;
    label: string;
    tab: typeof tab;
    targetId?: string;
    icon: React.ReactNode;
  }> = [
    { id: 'tokens', label: tokenSection.label, tab: 'tokens', targetId: 'hm-sec-token', icon: <tokenSection.icon className="w-3.5 h-3.5 shrink-0" /> },
    // hm:if mcp
    { id: 'mcp-snippet', label: '接入配置', tab: 'tokens', targetId: 'hm-sec-mcp-snippet', icon: <Copy className="w-3.5 h-3.5 shrink-0" /> },
    // hm:end
    { id: 'access', label: '访问安全策略', tab: 'access', icon: <Shield className="w-3.5 h-3.5 shrink-0" /> },
    { id: 'public', label: '游客门户', tab: 'public', icon: <Globe className="w-3.5 h-3.5 shrink-0" /> },
    { id: 'audit', label: '审计', tab: 'audit', icon: <FileText className="w-3.5 h-3.5 shrink-0" /> },
    { id: 'storage', label: '存储备份', tab: 'storage', icon: <HardDrive className="w-3.5 h-3.5 shrink-0" /> },
    { id: 'ssh', label: 'SSH', tab: 'ssh', icon: <Terminal className="w-3.5 h-3.5 shrink-0" /> },
    // hm:if network
    { id: 'nettrace', label: '网络与路由', tab: 'nettrace', icon: <Route className="w-3.5 h-3.5 shrink-0" /> },
    // hm:end
  ];

  // hm:if network
  useEffect(() => {
    if (isMobile && tab === 'nettrace') {
      const link = anchorScrollRef.current?.querySelector<HTMLElement>('[aria-current="page"]');
      if (link?.parentElement) link.parentElement.scrollLeft = link.offsetLeft - 12;
    }
  }, [tab, isMobile]);
  // hm:end
  const handleMobileAnchorClick = (item: (typeof mobileAnchors)[number], btnEl?: HTMLButtonElement | null) => {
    setActiveAnchor(item.id);
    setTab(item.tab);
    const scroller = anchorScrollRef.current;
    if (scroller && btnEl && scroller.scrollWidth > scroller.clientWidth + 2) {
      const targetLeft = Math.max(
        0,
        Math.round(
          btnEl.getBoundingClientRect().left -
            scroller.getBoundingClientRect().left +
            scroller.scrollLeft -
            (scroller.clientWidth - btnEl.offsetWidth) / 2
        )
      );
      scroller.scrollTo({ left: targetLeft, behavior: 'smooth' });
    }
    window.setTimeout(() => {
      if (item.targetId) {
        const el = document.getElementById(item.targetId);
        if (el) {
          el.scrollIntoView({ behavior: 'smooth', block: 'start' });
          return;
        }
      }
      window.scrollTo({ top: 0, behavior: 'smooth' });
    }, 40);
  };

  return (
    <div className="space-y-5 md:space-y-6">
      {/* PC 宽屏（≥1024px）简洁顶栏 */}
      <div className="hidden lg:flex items-center justify-between gap-3">
        <div className="flex items-baseline gap-2.5">
          <span className="text-[13px] text-[var(--hm-muted)]">{currentNavMeta.group}</span>
          <span aria-hidden="true" className="text-[var(--hm-muted)]/50">/</span>
          <h2 className="text-base font-semibold">{currentNavMeta.label}</h2>
        </div>
        {sysInfo?.version && (
          <StatusPill tone="neutral" className="font-mono text-[11px]">
            HostMoon v{sysInfo.version}
          </StatusPill>
        )}
      </div>

      {/* 中屏平板（768px ~ 1023px）保持原有横向分组导航零回归 */}
      <div className="hidden md:flex lg:hidden flex-wrap items-center justify-between gap-3">
        <SegmentedControl
          size="md"
          wrap
          value={tab}
          onChange={(v) => {
            const next = v as typeof tab;
            setTab(next);
            setActiveAnchor(next);
          }}
          options={[
            { value: 'tokens', label: tokenSection.label, icon: <tokenSection.icon className="w-3.5 h-3.5 shrink-0" /> },
            { value: 'ssh', label: 'SSH', icon: <Terminal className="w-3.5 h-3.5 shrink-0" /> },
            // hm:if network
            { value: 'nettrace', label: '网络与路由', icon: <Route className="w-3.5 h-3.5 shrink-0" /> },
            // hm:end
            { value: 'access', label: '访问安全策略', icon: <Shield className="w-3.5 h-3.5 shrink-0" /> },
            { value: 'public', label: '游客面板自定义', icon: <Globe className="w-3.5 h-3.5 shrink-0" /> },
            { value: 'storage', label: '存储治理 & 备份', icon: <HardDrive className="w-3.5 h-3.5 shrink-0" /> },
            { value: 'audit', label: '安全审计', icon: <FileText className="w-3.5 h-3.5 shrink-0" /> },
          ]}
        />
      </div>

      {/* 移动端吸顶分区锚点 chip 条（.hm-scroll-x，长页一跳直达） */}
      <div className="md:hidden sticky top-[var(--hm-sticky-top)] z-20 hm-mobile-bleed hm-mobile-insets py-2 bg-[var(--hm-bg)]/92 backdrop-blur-md border-b border-[var(--hm-border)]">
        <div ref={anchorScrollRef} className="flex items-center gap-1.5 hm-scroll-x">
          {mobileAnchors.map((item) => {
            const isActive =
              item.tab === 'tokens'
                ? tab === 'tokens' && activeAnchor === item.id
                : tab === item.tab;
            return (
              <button
                key={item.id}
                type="button"
                aria-current={isActive ? 'page' : undefined}
                onClick={(e) => handleMobileAnchorClick(item, e.currentTarget)}
                className={`hm-pill-btn min-h-9 px-3 text-xs whitespace-nowrap shrink-0 snap-start ${
                  isActive ? 'hm-pill-btn-active font-semibold' : ''
                }`}
              >
                {item.icon}
                <span>{item.label}</span>
              </button>
            );
          })}
        </div>
      </div>

      {/* 主体：PC ≥1024px 为经典左侧 w-52 垂直分组导航 + 右侧宽敞内容区 */}
      <div className="lg:flex lg:items-start lg:gap-6">
        <aside className="hidden lg:block w-52 shrink-0 sticky top-[calc(var(--hm-sticky-top)+16px)]">
          <nav aria-label="系统设置分组导航" className="hm-card p-2.5 space-y-4 max-h-[calc(100dvh-var(--hm-sticky-top)-36px)] overflow-y-auto">
            {desktopNavGroups.map((group) => (
              <div key={group.title} className="space-y-1">
                <div className="px-2.5 pt-1 pb-0.5 text-[10.5px] font-semibold uppercase tracking-wider text-[var(--hm-muted)]">
                  {group.title}
                </div>
                <div className="space-y-0.5">
                  {group.items.map((item) => {
                    const active = tab === item.id;
                    return (
                      <button
                        key={item.id}
                        type="button"
                        onClick={() => {
                          setTab(item.id);
                          setActiveAnchor(item.id);
                        }}
                        aria-current={active ? 'page' : undefined}
                        className={`w-full flex items-center justify-between gap-2 px-2.5 py-2.5 rounded-[9px] text-[13px] text-left transition ${
                          active
                            ? 'bg-[var(--hm-selected)] text-[var(--hm-text)] font-semibold border border-hm-gold/35'
                            : 'text-[var(--hm-muted)] hover:text-[var(--hm-text)] hover:bg-[var(--hm-surface-2)] border border-transparent'
                        }`}
                      >
                        <span className="flex items-center gap-2 min-w-0">
                          <span className={active ? 'text-hm-gold-text' : 'opacity-90'}>{item.icon}</span>
                          <span className="truncate">{item.label}</span>
                        </span>
                        {typeof item.badge === 'number' && item.badge > 0 && (
                          <StatusPill
                            tone={active ? 'info' : 'neutral'}
                            className="px-1.5 py-0 text-[10px] font-mono leading-4"
                          >
                            {item.badge}
                          </StatusPill>
                        )}
                      </button>
                    );
                  })}
                </div>
              </div>
            ))}
          </nav>
        </aside>

        <div className="flex-1 min-w-0 space-y-4">
      {msg && (
        <div className="p-3 rounded-xl bg-hm-positive/12 border border-hm-positive/28 text-hm-ok text-xs flex items-center justify-between gap-2">
          <span className="min-w-0 break-words">{msg}</span>
          <button type="button" onClick={() => setMsg('')} aria-label="关闭消息" className="shrink-0 p-1 rounded-md hover:bg-black/5 dark:hover:bg-white/10">✕</button>
        </div>
      )}
      {err && (
        <div className="p-3 rounded-xl bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs flex items-center justify-between gap-2">
          <span className="min-w-0 break-words">{err}</span>
          <button type="button" onClick={() => setErr('')} aria-label="关闭错误" className="shrink-0 p-1 rounded-md hover:bg-black/5 dark:hover:bg-white/10">✕</button>
        </div>
      )}

      {/* API Token */}
      {tab === 'tokens' && renderRootCAStatus()}
      {tab === 'tokens' && (
          <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start min-w-0">
            <div id="hm-sec-token" className="xl:col-span-7 min-w-0 max-w-full hm-card p-4 md:p-5 space-y-4 text-xs scroll-mt-[calc(var(--hm-sticky-top)+60px)]">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 className="font-semibold text-sm text-[var(--hm-text)] flex items-center gap-2">
                  <Key className="w-4 h-4 text-hm-accent" /> {tokenSection.title}
                </h3>
                <span className="text-[11px] text-[var(--hm-muted)]">默认只读 · 90 天过期</span>
              </div>

              <form onSubmit={createToken} className="space-y-3.5">
                <div>
                  <label htmlFor="hm-tok-name" className="block text-[var(--hm-muted)] mb-1">Token 名称 *</label>
                  <input
                    id="hm-tok-name"
                    required
                    value={newTokName}
                    onChange={(e) => setNewTokName(e.target.value)}
                    placeholder="如：ops-agent-prod / ci-readonly"
                    className="hm-input w-full h-10 px-3"
                  />
                </div>
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <div>
                    <label className="block text-[var(--hm-muted)] mb-1">权限范围</label>
                    <SelectDropdown
                      size="md"
                      className="w-full"
                      sheetTitle="选择 Token 权限范围"
                      value={newTokScope}
                      onChange={(v) => setNewTokScope(v as any)}
                      options={[
                        { value: 'read_only', label: '只读（推荐）', sublabel: 'read_only' },
                        { value: 'ops_standard', label: '运维', sublabel: 'ops_standard' },
                        { value: 'admin_full', label: '完全管理', sublabel: 'admin_full' },
                      ]}
                    />
                  </div>
                  <div>
                    <label htmlFor="hm-tok-days" className="block text-[var(--hm-muted)] mb-1">Token 有效天数 (1-365 天)</label>
                    <input
                      id="hm-tok-days"
                      type="number"
                      inputMode="numeric"
                      min={1}
                      max={365}
                      value={newTokDays}
                      onChange={(e) => setNewTokDays(Number(e.target.value))}
                      placeholder="90"
                      className="hm-input w-full h-10 px-3 font-mono tabular-nums"
                    />
                  </div>
                </div>

                {/* 多选可操作主机范围限制：加搜索/全选/清空，舒展 max-h 杜绝末行被腰斩 */}
                {hosts.length > 0 && (
                  <div className="space-y-2">
                    <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]">
                      <span className="text-[var(--hm-muted)]">
                        限定可操作主机范围（留空 = 不限主机）
                      </span>
                      <div className="flex items-center gap-2 shrink-0">
                        <StatusPill tone="neutral" className="font-mono text-[10px]">
                          已选 {newTokHosts.length} / {hosts.length}
                        </StatusPill>
                        <button
                          type="button"
                          onClick={() => {
                            const ids = filteredTokHosts.map((h) => h.id);
                            setNewTokHosts((prev) => Array.from(new Set([...prev, ...ids])));
                          }}
                          className="text-hm-accent hover:underline font-medium"
                        >
                          {tokHostQuery.trim() ? '全选匹配' : '全选'}
                        </button>
                        {newTokHosts.length > 0 && (
                          <button
                            type="button"
                            onClick={() => setNewTokHosts([])}
                            className="text-[var(--hm-muted)] hover:text-hm-error"
                          >
                            清空
                          </button>
                        )}
                      </div>
                    </div>
                    {hosts.length > 6 && (
                      <GlassInput
                        size="sm"
                        value={tokHostQuery}
                        onValueChange={setTokHostQuery}
                        start={<Search className="w-3.5 h-3.5" />}
                        clearLabel="清空"
                        placeholder="搜索主机名 / IATA / 地区..."
                        className="w-full"
                      />
                    )}
                    <div className="hm-card-subtle flex flex-wrap gap-2 max-h-56 overflow-y-auto p-3">
                      {filteredTokHosts.map((h) => {
                        const active = newTokHosts.includes(h.id);
                        return (
                          <button
                            type="button"
                            key={h.id}
                            onClick={() => toggleNewTokHost(h.id)}
                            className={`hm-pill-btn px-3 py-1.5 text-[11.5px] leading-none mobile:min-h-9 ${
                              active ? 'hm-pill-btn-active font-medium' : ''
                            }`}
                          >
                            {h.name}
                          </button>
                        );
                      })}
                      {filteredTokHosts.length === 0 && (
                        <span className="text-[11px] text-[var(--hm-muted)] py-1">无匹配主机</span>
                      )}
                    </div>
                  </div>
                )}

                <GlassButton
                  type="submit"
                  size="md"
                  material="tinted"
                  disabled={tokBusy}
                  className="w-full hm-primary"
                >
                  {tokBusy ? '创建中...' : '创建 Token'}
                </GlassButton>
              </form>

              {issuedPlain && (
                <div className="p-3 rounded-xl bg-hm-caution/12 border border-hm-caution/30 space-y-1.5">
                  <div className="text-hm-warn font-semibold">一次性明文凭证（离开本页即销毁，请立即保存）：</div>
                  <div className="flex items-center gap-2">
                    <code className="hm-terminal flex-1 min-w-0 p-2 rounded-lg border font-mono text-amber-200 break-all select-all">{issuedPlain}</code>
                    <GlassButton
                      size="sm"
                      material="clear"
                      aria-label="复制明文 Token"
                      onClick={() => handleCopy('tok', issuedPlain, '明文 Token 已复制')}
                      icon={copied === 'tok' ? <Check className="text-hm-ok" /> : <Copy />}
                      className="w-8 !px-0 shrink-0"
                    />
                  </div>
                </div>
              )}

              {/* W-09: Token 列表清晰标注吊销 / 过期 / 最近使用 / 主机范围 */}
              <div className="pt-3 border-t border-[var(--hm-border)] space-y-2">
                <div className="flex items-center justify-between text-[11px] text-[var(--hm-muted)]">
                  <span className="font-medium text-[var(--hm-text)] tabular-nums">已签发凭证 ({tokens.length})</span>
                  <StatusPill tone="ok" className="font-mono text-[10px]">
                    生效中 {activeTokenCount}
                  </StatusPill>
                </div>
                <div className="space-y-2 max-h-80 overflow-y-auto pr-0.5">
                  {tokens.map((t) => {
                    const isExpired = !t.revoked && t.expires_at && new Date(t.expires_at).getTime() < Date.now();
                    const inactive = !!t.revoked || !!isExpired;
                    return (
                      <div key={t.id} className={`hm-card-subtle px-3 py-2.5 flex items-center justify-between gap-2 ${inactive ? 'opacity-55' : ''}`}>
                        <div className="min-w-0 space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-medium text-[var(--hm-text)] break-all">{t.name}</span>
                            <StatusPill tone="info" className="font-mono text-[10px] px-1.5 py-0">
                              {t.scope}
                            </StatusPill>
                            {t.revoked ? (
                              <StatusPill tone="error" className="text-[10px] px-1.5 py-0">已吊销</StatusPill>
                            ) : isExpired ? (
                              <StatusPill tone="warn" className="text-[10px] px-1.5 py-0">已过期</StatusPill>
                            ) : (
                              <StatusPill tone="ok" className="text-[10px] px-1.5 py-0">生效中</StatusPill>
                            )}
                            {Array.isArray(t.allowed_hosts) && t.allowed_hosts.length > 0 && (
                              <StatusPill tone="violet" className="text-[10px] px-1.5 py-0">
                                限 {t.allowed_hosts.length} 台主机
                              </StatusPill>
                            )}
                          </div>
                          <div className="text-[10px] text-[var(--hm-muted)] font-mono tabular-nums flex flex-wrap gap-x-3 gap-y-0.5">
                            <span>{t.prefix}...</span>
                            <span>过期: {t.expires_at ? fmtTime(t.expires_at) : '—'}</span>
                            <span>最近使用: {t.last_used_at ? fmtTime(t.last_used_at) : '从未使用'}</span>
                          </div>
                        </div>
                        {!t.revoked && (
                          <button
                            type="button"
                            onClick={() => revokeToken(t)}
                            className="hm-pill-btn h-7 px-3 text-[11px] !text-hm-error hover:!border-hm-negative/40 hover:!bg-hm-negative/10 shrink-0 mobile:min-h-9"
                          >
                            吊销
                          </button>
                        )}
                      </div>
                    );
                  })}
                  {tokens.length === 0 && <div className="text-center text-[var(--hm-muted)] py-4">暂无已签发的 Token</div>}
                </div>
              </div>
            </div>

            <div className="xl:col-span-5 min-w-0 max-w-full space-y-4 xl:sticky xl:top-[calc(var(--hm-sticky-top)+16px)]">
              {/* hm:if mcp */}
              <MCPClientConfig publicUrl={sysInfo?.mcp_public_url} issuedPlain={issuedPlain} copied={copied} handleCopy={handleCopy} />
              {/* hm:end */}

              <div className="hm-card p-4 space-y-2.5 text-xs">
                <div className="font-semibold text-[var(--hm-text)] flex items-center gap-1.5">
                  <ShieldCheck className="w-4 h-4 text-hm-ok shrink-0" />
                  <span>Token 权限分级说明</span>
                </div>
                <div className="space-y-1.5 text-[11px]">
                  <div className="hm-card-subtle p-2.5 flex items-start justify-between gap-2">
                    <StatusPill tone="ok" className="font-mono text-[10px] px-1.5 py-0">read_only</StatusPill>
                    <span className="text-[var(--hm-muted)] text-right">仅可查询集群、指标、服务与告警等信息</span>
                  </div>
                  <div className="hm-card-subtle p-2.5 flex items-start justify-between gap-2">
                    <StatusPill tone="info" className="font-mono text-[10px] px-1.5 py-0">ops_standard</StatusPill>
                    <span className="text-[var(--hm-muted)] text-right">含只读权限 + 受控主机命令执行、传输与诊断</span>
                  </div>
                  <div className="hm-card-subtle p-2.5 flex items-start justify-between gap-2">
                    <StatusPill tone="warn" className="font-mono text-[10px] px-1.5 py-0">admin_full</StatusPill>
                    <span className="text-[var(--hm-muted)] text-right">含全部管理变更能力（建议严格绑定目标主机与短周期）</span>
                  </div>
                </div>
              </div>
            </div>
          </div>
      )}

      {/* 1.2 SSH 全局连接设置与全网活跃会话（按需懒加载） */}
      {tab === 'ssh' && (
        <Suspense fallback={<SettingsTabFallback />}>
          <LazyDirectSSHSettingsTab
            defaultSSHUser={defaultSSHUser}
            setDefaultSSHUser={setDefaultSSHUser}
            sshSettingsUpdatedAt={sshSettingsUpdatedAt}
            sshSettingsSaving={sshSettingsSaving}
            launchNativeTerminal={launchNativeTerminal}
            sshToggleSaving={sshToggleSaving}
            sshNativeSyncEpoch={sshNativeSyncEpoch}
            nativeSSHSupport={nativeSSHSupport}
            saveDirectSSHSettings={saveDirectSSHSettings}
            toggleLaunchNativeTerminal={toggleLaunchNativeTerminal}
            // hm:if webssh
            webSSHEnabled={webSSHEnabled}
            sshWebSyncEpoch={sshWebSyncEpoch}
            isMobileSSHDevice={isMobileSSHDevice}
            effectiveSSHAction={effectiveSSHAction}
            toggleWebSSHEnabled={toggleWebSSHEnabled}
            // hm:end
          />
        </Suspense>
      )}

      {/* 2. 访问安全策略（按需懒加载） */}
      {(tab === 'access' || accessOpened) && (
        <Suspense fallback={tab === 'access' ? <SettingsTabFallback /> : null}>
          <LazyAccessSecurityTab
            active={tab === 'access'}
            rootCAStatusNode={renderRootCAStatus()}
            passkeys={passkeys}
            newPasskeyName={newPasskeyName}
            setNewPasskeyName={setNewPasskeyName}
            passkeyBusy={passkeyBusy}
            passwordEnabled={passwordEnabled}
            handleAddPasskey={handleAddPasskey}
            handleDeletePasskey={handleDeletePasskey}
            oldPwd={oldPwd}
            setOldPwd={setOldPwd}
            newPwd={newPwd}
            setNewPwd={setNewPwd}
            pwdSaving={pwdSaving}
            changePassword={changePassword}
            handleDisablePassword={handleDisablePassword}
          />
        </Suspense>
      )}

      {/* 3. 游客纯只读面板自定义（按需懒加载） */}
      {tab === 'public' && !portal.state && tabLoading.public && (
        <div className="hm-card p-8 text-center text-xs text-[var(--hm-muted)]">正在加载游客面板配置…</div>
      )}
      {tab === 'public' && portal.state && (
        <Suspense fallback={<SettingsTabFallback />}>
          <LazyPublicPortalSettingsTab
            isMobile={isMobile}
            hosts={hosts}
            portal={portal}
            hostPubLock={hostPubLock}
            hostPubOptimistic={hostPubOptimistic}
            hostPubSyncEpoch={hostPubSyncEpoch}
            hostAliasDraft={hostAliasDraft}
            setHostAliasDraft={setHostAliasDraft}
            onPreviewPublic={onPreviewPublic}
            updateHostPublicPatch={updateHostPublicPatch}
          />
        </Suspense>
      )}

      {/* 4. 数据保留策略与存储治理（按需懒加载 + 响应式单份列表） */}
      {tab === 'storage' && (
        <Suspense fallback={<SettingsTabFallback />}>
          <LazyStorageRetentionTab
            isMobile={isMobile}
            storageUsage={storageUsage}
            storageRefreshing={storageRefreshing}
            retEnforcing={retEnforcing}
            retSaving={retSaving}
            retMetricsDays={retMetricsDays}
            setRetMetricsDays={setRetMetricsDays}
            retNetworkDays={retNetworkDays}
            setRetNetworkDays={setRetNetworkDays}
            hostRetDraft={hostRetDraft}
            setHostRetDraft={setHostRetDraft}
            hostRetBusy={hostRetBusy}
            enforceRetentionNow={enforceRetentionNow}
            recalculateUsage={refreshUsage}
            saveGlobalRetention={saveGlobalRetention}
            saveHostRetention={saveHostRetention}
            purgeHostMetrics={purgeHostMetrics}
          />
        </Suspense>
      )}

      {/* hm:if network */}
      {tab === 'nettrace' && (
        <div className="space-y-4">
          <SegmentedControl<'global' | 'china'>
            aria-label="网络与路由分区"
            size="md"
            fill={isMobile}
            value={networkSection}
            onChange={(next) => {
              if (next === 'china') setChinaOpened(true);
              setNetworkSection(next);
            }}
            options={[
              { value: 'global', label: '全球网络', icon: <Globe className="w-4 h-4" /> },
              { value: 'china', label: '中国四网', icon: <MapPinned className="w-4 h-4" /> },
            ]}
          />
          {chinaOpened && (
            <div hidden={networkSection !== 'china'}>
              <Suspense fallback={<SettingsTabFallback />}>
                <LazyChinaTargetsPage hosts={hosts} initialHostId={initialChinaHost}
                  onChange={onChinaTargetsChange} onAddHost={onAddProbeHost} />
              </Suspense>
            </div>
          )}
          <Suspense fallback={<SettingsTabFallback />}>
            <LazyNettraceSettingsTab section={networkSection} isMobile={isMobile} hosts={hosts} {...networkProps} />
          </Suspense>
        </div>
      )}
      {/* hm:end */}

      {/* 5. 审计日志（按需懒加载 + 响应式单份列表） */}
      {tab === 'audit' && (
        <Suspense fallback={<SettingsTabFallback />}>
          <LazyAuditLogsTab
            isMobile={isMobile}
            audits={audits}
            filteredAudits={filteredAudits}
            auditQuery={auditQuery}
            setAuditQuery={setAuditQuery}
            auditRefreshing={auditRefreshing}
            refreshAudits={refreshAudits}
          />
        </Suspense>
      )}
        </div>
      </div>

      {/* 危险操作统一 Liquid Glass 确认弹窗（高危不可逆操作启用滑动确认） */}
      <ConfirmGlassDialog
        open={!!confirmSheet}
        onOpenChange={(open) => {
          if (!open) setConfirmSheet(null);
        }}
        title={confirmSheet?.title || '确认操作'}
        description={confirmSheet?.description}
        confirmLabel={confirmSheet?.confirmLabel || '确认'}
        cancelLabel="取消"
        confirmVariant={confirmSheet?.confirmVariant ?? (confirmSheet?.tone === 'warning' ? 'solid' : 'destructive')}
        confirmClassName={
          confirmSheet?.tone === 'warning'
            ? 'bg-hm-caution text-[#111318] dark:text-[#111318]'
            : ''
        }
        slideToConfirm={Boolean(confirmSheet?.slideToConfirm)}
        slideLabel={confirmSheet?.slideLabel}
        slideColor={
          confirmSheet?.tone === 'warning'
            ? 'bg-hm-caution text-[#111318] dark:text-[#111318]'
            : 'bg-hm-danger text-white'
        }
        icon={
          <AlertTriangle
            className={`w-5 h-5 ${
              confirmSheet?.tone === 'warning'
                ? 'text-hm-warn'
                : 'text-hm-error'
            }`}
          />
        }
        onConfirm={async () => {
          if (confirmSheet) {
            await confirmSheet.onConfirm();
          }
        }}
      />

      {/* 高危凭据变更密码重新认证 Liquid Glass 弹窗（按需懒加载，避免拉入首屏 vendor-glass-core） */}
      {reauthPwdOpen && (
        <Suspense fallback={null}>
          <LazyReauthPasswordDialog
            open={reauthPwdOpen}
            value={reauthPwdValue}
            onValueChange={setReauthPwdValue}
            onSettle={settleReauthPassword}
          />
        </Suspense>
      )}
    </div>
  );
};
