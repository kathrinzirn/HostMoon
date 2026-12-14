import React, { Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  LayoutDashboard, Bell,
  Moon, Sun, LogOut, Search, Plus, Eye, Command, AlertTriangle, RefreshCw, Fingerprint,
  ChevronLeft, ChevronRight, ChevronDown, X, User, PanelLeftClose, PanelLeftOpen,
  ArrowRight, Lock, Server, Zap
} from 'lucide-react';
import {
  GlassButton,
  GlassButtonGroup,
  GlassButtonGroupItem,
  GlassButtonGroupSeparator,
  GlassField as Field,
  GlassFieldLabel as FieldLabel,
  GlassInput,
  GlassInputError,
  ensureQuickGlassTempo,
} from '@/components/ui/GlassPrimitives';
import type { GlassSearchLayer } from '@/components/liquid-glass/glass-search';
import { apiFetch, REVALIDATE, onUnauthorized, zhCollator } from './api';
import { isPasskeySupported, loginWithPasskey } from './webauthn';
import { ErrorBoundary, lazyWithRetry as lazy } from './components/ErrorBoundary';
import {
  consumePendingNav,
  isServerBuildOutdated,
  setCurrentNavSnapshot,
  triggerChunkReload,
} from './utils/chunkRecovery';
import { DirectSSHButton, DirectSSHProvider } from './components/DirectSSHButton';
import { loadHostIPFamilyMap, resolvePreferredHostPublicIP } from './utils/directSsh';
import { buildHostsMetaFingerprint } from './utils/fleetStability';
import { publishLiveFleet } from './utils/fleetStore';
import { useFleetUpgrade } from './hooks/useFleetUpgrade';
import {
  Sheet,
  hasOpenTopLayerGlassOverlay,
  useOverlayStackEntry,
} from './components/ui/Sheet';
import { AppSplashLoader, PageSkeleton } from './components/ui/ShellLoading';
import { BrandLogo } from './components/ui/BrandLogo';
import {
  ConfirmGlassDialog,
  StatusPill,
  markToasterReady,
  notify,
  subscribeToastActivation,
} from './components/ui/GlassSurface';
import { SegmentedControl } from './components/SegmentedControl';
import { useIsMobile, useMediaQuery } from './hooks/useMediaQuery';
import { MobileTabBar, NavigationRail, navItems, navById, moreItems, type NavKey } from './components/AppNavigation';

// 按路由与门户彻底动态拆包：游客首屏零下载管理端页面、零下载 ECharts 与世界地图
// 对懒加载页面统一包 React.memo，阻断 App 顶栏/命令搜索(cmdQuery)/弹窗状态变化引发整页重渲染
function lazyPage<T extends React.ComponentType<any>>(loader: () => Promise<{ default: T }>) {
  return React.memo(lazy(loader, <PageSkeleton />));
}
const OverviewPage = lazyPage(() => import('./pages/OverviewPage').then((m) => ({ default: m.OverviewPage })));
const HostDetailPage = lazyPage(() => import('./pages/HostDetailPage').then((m) => ({ default: m.HostDetailPage })));
// hm:if network
import { ChinaSetupHint } from './components/network/ChinaSetupHint';
import type { TargetSettings } from './utils/chinaTargets';
const NetworkPage = lazyPage(() => import('./pages/NetworkPage').then((m) => ({ default: m.NetworkPage })));
// hm:end
// 告警入口始终可用。构建时可以注册包含告警页的工作台，直接复用聚焦、刷新和返回行为。
const AlertCenter = [
  lazyPage(() => import('./pages/AlertsPage').then((m) => ({ default: m.AlertsPage }))),
][0];
const SettingsPage = lazyPage(() => import('./pages/SettingsPage').then((m) => ({ default: m.SettingsPage })));
const AddHostModal = lazy(() => import('./components/AddHostModal').then((m) => ({ default: m.AddHostModal })));
const PublicPortal = lazy(
  () => import('./portals/PublicPortal').then((m) => ({ default: m.PublicPortal })),
  <AppSplashLoader title="HostMoon Status" subtitle="正在加载状态页…" />
);
const GlassSearch = lazy(() => {
  ensureQuickGlassTempo();
  return import('@/components/liquid-glass/glass-search').then((m) => ({ default: m.GlassSearch }));
});
const LazyGlassToaster = lazy(() => {
  ensureQuickGlassTempo();
  return import('@/components/liquid-glass/glass-toast').then((m) => {
    const ReadyGlassToaster: React.FC = () => {
      useEffect(() => {
        markToasterReady();
      }, []);
      return (
        <m.GlassToaster
          gather={false}
          className="mobile:mb-[var(--hm-tabbar-h)]!"
          side="bottom"
          align="end"
          title="HostMoon"
          labels={{ less: '收起', clear: '清空' }}
        />
      );
    };
    return { default: ReadyGlassToaster };
  });
});

/** 独立订阅首条通知事件，仅在真正触发 toast 后懒挂载 GlassToaster（避免触发 App 根树重渲染与首屏加载 vendor-glass-core） */
const LazyToasterHost: React.FC = React.memo(() => {
  const [mounted, setMounted] = useState(false);
  useEffect(() => subscribeToastActivation(() => setMounted(true)), []);
  if (!mounted) return null;
  return (
    <Suspense fallback={null}>
      <LazyGlassToaster />
    </Suspense>
  );
});

const EMPTY_HOSTS: any[] = [];
const FLEET_POLL_INTERVAL_MS = 10_000;

/** 与官方 glass-search.tsx 保持一致的 NFKD 去音标 + 小写归一化（如 "munchen" 匹配 "München"） */
const foldSearchText = (text: string): string =>
  text
    .normalize('NFKD')
    .replace(/[\u0300-\u036f]/g, '')
    .replace(/ı/g, 'i')
    .toLowerCase();

/** 严格校验登出接口返回 `{ ok: true }`，防止反代 200 HTML 登录页误报已退出 */
const isLogoutResponseConfirmed = (res: unknown): boolean =>
  Boolean(res && typeof res === 'object' && (res as { ok?: unknown }).ok === true);

declare global {
  interface Window {
    __HOSTMOON_PORTAL__?: 'admin' | 'public';
    __HOSTMOON_SUMMARY_PROMISE__?: Promise<any> | null;
    __HM_ADMIN_BOOT__?: {
      me?: Promise<any> | null;
      fleet?: Promise<any> | null;
    } | null;
  }
}

const VALID_NAV_KEYS = new Set(navItems.map(item => item.id));
let cachedPendingNav: { nav: NavKey; hostId: string | null } | null | undefined;
function readInitialPendingNav(): { nav: NavKey; hostId: string | null } | null {
  if (cachedPendingNav !== undefined) return cachedPendingNav;
  const raw = consumePendingNav();
  cachedPendingNav = raw && VALID_NAV_KEYS.has(raw.nav as NavKey)
    ? { nav: raw.nav as NavKey, hostId: raw.hostId }
    : null;
  return cachedPendingNav;
}
type ThemePref = 'dark' | 'light' | 'system';

function readStoredThemePref(): ThemePref {
  try {
    const raw = localStorage.getItem('hm_theme');
    if (raw === 'light' || raw === 'dark') return raw;
    return 'system';
  } catch {
    return 'system';
  }
}

/** 格式化侧栏与弹窗中的当前账号显示名（例如 admin:admin → Admin） */
function formatActorLabel(actor?: string | null): string {
  const raw = String(actor ?? '').trim();
  if (!raw) return 'Admin';
  const colonIdx = raw.indexOf(':');
  const display = colonIdx >= 0 ? raw.slice(colonIdx + 1).trim() || raw.slice(0, colonIdx).trim() : raw;
  if (display.toLowerCase() === 'admin') return 'Admin';
  return display;
}

function syncThemeColorMeta(isLight: boolean): void {
  if (typeof document === 'undefined') return;
  const color = isLight ? '#F3F6FA' : '#091523';
  const metas = document.querySelectorAll('meta[name="theme-color"]');
  metas.forEach((meta) => {
    meta.setAttribute('content', color);
  });
}

function readHistoryStateObj(): Record<string, unknown> {
  if (typeof window === 'undefined') return {};
  const st = window.history.state;
  if (st && typeof st === 'object' && !Array.isArray(st)) {
    return { ...(st as Record<string, unknown>) };
  }
  return {};
}

function readHistoryHostId(): string | undefined {
  const st = readHistoryStateObj();
  return typeof st.__hmHostId === 'string' && st.__hmHostId ? st.__hmHostId : undefined;
}

function readHistorySheetId(): string | undefined {
  const st = readHistoryStateObj();
  return typeof st.__hmSheetId === 'string' && st.__hmSheetId ? st.__hmSheetId : undefined;
}

export const App: React.FC = () => {
  const isDedicatedPublic = window.__HOSTMOON_PORTAL__ === 'public';
  const isMobile = useIsMobile();
  const systemPrefersLight = useMediaQuery('(prefers-color-scheme: light)');

  const [themePref, setThemePref] = useState<ThemePref>(readStoredThemePref);
  const [publicDefaultLight, setPublicDefaultLight] = useState<boolean | null>(null);
  const [previewPublic, setPreviewPublic] = useState(false);
  const lightTheme =
    themePref === 'system'
      ? (isDedicatedPublic || previewPublic) && publicDefaultLight !== null
        ? publicDefaultLight
        : systemPrefersLight
      : themePref === 'light';

  const [authChecked, setAuthChecked] = useState(false);
  const [user, setUser] = useState<any>(null);
  // 仅监控页面需要数字补间。等待模块时正常显示原始数值，切回登录页则不再监听。
  const showMetrics = Boolean(user) || isDedicatedPublic || previewPublic;
  useEffect(() => {
    if (!showMetrics) return;
    const root = document.getElementById('root');
    if (!root) return;
    let active = true;
    let disconnect: (() => void) | undefined;
    void import('./utils/autoNumberMotion').then(({ observeNumericMutations }) => {
      if (active) disconnect = observeNumericMutations(root);
    }).catch(() => {});
    return () => {
      active = false;
      disconnect?.();
    };
  }, [showMetrics]);

  const loginFormRef = useRef<HTMLFormElement>(null);

  const [loginUser, setLoginUser] = useState('admin');
  const [loginPwd, setLoginPwd] = useState('');
  const [loginErr, setLoginErr] = useState('');
  const [loginPending, setLoginPending] = useState(false);
  const [logoutUnconfirmed, setLogoutUnconfirmed] = useState(false);
  const [logoutRetrying, setLogoutRetrying] = useState(false);
  const loginInFlightRef = useRef(false);
  const [desktopCmdQuery, setDesktopCmdQuery] = useState('');
  const [passkeyStatus, setPasskeyStatus] = useState<{ has_passkey: boolean; password_enabled: boolean }>({
    has_passkey: false,
    password_enabled: true,
  });
  const [passkeyPending, setPasskeyPending] = useState(false);
  const [passwordExpanded, setPasswordExpanded] = useState(false);

  const [nav, setNav] = useState<NavKey>(() => readInitialPendingNav()?.nav ?? 'overview');
  const [selectedHostId, setSelectedHostId] = useState<string | null>(() => readInitialPendingNav()?.hostId ?? null);
  const selectedHostIdRef = useRef<string | null>(null);
  selectedHostIdRef.current = selectedHostId;
  const hostInHistory = useRef(false);

  useEffect(() => {
    setCurrentNavSnapshot(nav, selectedHostId);
    // 桌面详情不入栈。切成窄屏后，全屏图表等浮层可以单独入栈、出栈。
    hostInHistory.current = selectedHostId !== null && readHistoryHostId() === selectedHostId;
  }, [nav, selectedHostId]);

  const [alertsFocusIntent, setAlertsFocusIntent] = useState<{
    subTab: 'incidents';
    incFilter: 'firing';
    nonce: number;
  } | null>(null);
  const alertsFocusNonceRef = useRef(0);
  // hm:if network
  const [chinaEntry, setChinaEntry] = useState<string>();
  const [chinaTargetCount, setChinaTargetCount] = useState<number | null>(null);
  const [chinaConfigured, setChinaConfigured] = useState(false);
  const syncChinaTargets = useCallback((cfg: TargetSettings) => {
    setChinaTargetCount(cfg.china_isp_targets?.length ?? null);
    setChinaConfigured(Boolean(cfg.china_isp_configured));
  }, []);
  useEffect(() => {
    if (!user || isDedicatedPublic) {
      setChinaTargetCount(null);
      setChinaEntry(undefined);
      return;
    }
    if (nav !== 'network' && nav !== 'overview') return;
    const controller = new AbortController();
    apiFetch<TargetSettings>('/api/v1/settings/network-probe', { ...REVALIDATE, signal: controller.signal })
      .then(cfg => { if (!controller.signal.aborted) syncChinaTargets(cfg); })
      .catch(() => { if (!controller.signal.aborted) setChinaTargetCount(null); });
    return () => controller.abort();
  }, [user, isDedicatedPublic, nav, syncChinaTargets]);
  const [networkHeaderHost, setNetworkHeaderHost] = useState<HTMLDivElement | null>(null);
  // hm:end
  const [fleet, setFleet] = useState<any>(null);
  const [fleetFailCount, setFleetFailCount] = useState(0);
  const [fleetUpdatedAt, setFleetUpdatedAt] = useState<number>(0);
  const fleetUpdatedAtRef = useRef<number>(0);
  const fleetInFlightRef = useRef<number>(0);
  const fleetReqSeqRef = useRef<number>(0);
  const [nowSec, setNowSec] = useState<number>(() => Math.floor(Date.now() / 1000));
  const [showAddHost, setShowAddHost] = useState(false);
  const [showCmd, setShowCmd] = useState(false);
  const [cmdQuery, setCmdQuery] = useState('');
  const [syncingFleet, setSyncingFleet] = useState(false);
  const [sidebarCollapsed, setSidebarCollapsed] = useState<boolean>(() => {
    try {
      return localStorage.getItem('hm_sidebar_collapsed') === '1';
    } catch {
      return false;
    }
  });
  const [showMoreSheet, setShowMoreSheet] = useState(false);
  const [showLogoutDialog, setShowLogoutDialog] = useState(false);

  const toggleSidebarCollapsed = useCallback(() => {
    setSidebarCollapsed((prev) => {
      const next = !prev;
      try {
        localStorage.setItem('hm_sidebar_collapsed', next ? '1' : '0');
      } catch {
        // ignore
      }
      return next;
    });
  }, []);

  // 同步 class="dark"/"light"、data-theme、colorScheme，并通知所有 WebGL2 GlassLayer 立即按新主题重采样底色与折射背景
  useEffect(() => {
    const root = document.documentElement;
    root.classList.toggle('light', lightTheme);
    root.classList.toggle('dark', !lightTheme);
    root.setAttribute('data-theme', lightTheme ? 'light' : 'dark');
    root.style.colorScheme = lightTheme ? 'light' : 'dark';
    syncThemeColorMeta(lightTheme);
    try {
      if (themePref === 'system') {
        localStorage.removeItem('hm_theme');
      } else {
        localStorage.setItem('hm_theme', themePref);
      }
    } catch {
      // ignore storage errors
    }
    const initialHosts = document.querySelectorAll('[data-glass-host]');
    if (initialHosts.length === 0) return;
    const dispatchGlassMeasure = (nodes: NodeListOf<Element>) => {
      nodes.forEach((el) => {
        el.dispatchEvent(new Event('glass-measure'));
      });
    };
    const notifyGlassHosts = () => {
      const hosts = document.querySelectorAll('[data-glass-host]');
      if (hosts.length === 0) return;
      dispatchGlassMeasure(hosts);
    };
    // 立即重测 1 次，并在下一帧及越过 120ms dom-snapshot 节流窗后各补 1 次，确保所有 GlassCard/Button/Input 零滞留
    dispatchGlassMeasure(initialHosts);
    const rafId = window.requestAnimationFrame(notifyGlassHosts);
    const timerId = window.setTimeout(notifyGlassHosts, 150);
    return () => {
      window.cancelAnimationFrame(rafId);
      window.clearTimeout(timerId);
    };
  }, [lightTheme, themePref]);

  const openHostDetail = useCallback(
    (hostId: string, opts?: { replaceFromSheet?: boolean }) => {
      setSelectedHostId(hostId);
      if (typeof window === 'undefined') return;
      try {
        const cur = readHistoryStateObj();
        // 在手机上进入详情后切宽屏，搜索切换主机时继续沿用同一条历史记录。
        if (!isMobile) {
          if (hostInHistory.current && !readHistorySheetId()) {
            window.history.replaceState({ ...cur, __hmHostId: hostId }, '');
          }
          return;
        }
        delete cur.__hmSheetId;
        if (opts?.replaceFromSheet && readHistorySheetId()) {
          window.history.replaceState({ ...cur, __hmHostId: hostId }, '');
        } else if (cur.__hmHostId !== hostId) {
          window.history.pushState({ ...cur, __hmHostId: hostId }, '');
        }
      } catch {
        // ignore
      }
    },
    [isMobile]
  );

  const closeHostDetail = useCallback(() => {
    if (hostInHistory.current && readHistoryHostId() && !readHistorySheetId()) {
      window.history.back();
      return;
    }
    setSelectedHostId(null);
  }, []);

  useEffect(() => {
    if (typeof window === 'undefined') return;
    const onPopState = () => {
      if (selectedHostIdRef.current !== null && !hostInHistory.current) return;
      const nextHostId = readHistoryHostId();
      if (!nextHostId) {
        if (selectedHostIdRef.current !== null) {
          setSelectedHostId(null);
        }
        return;
      }
      if (selectedHostIdRef.current !== null && nextHostId !== selectedHostIdRef.current) {
        setSelectedHostId(nextHostId);
      } else if (selectedHostIdRef.current === null && !readHistorySheetId()) {
        try {
          const cur = readHistoryStateObj();
          delete cur.__hmHostId;
          window.history.replaceState(cur, '');
        } catch {
          // ignore
        }
      }
    };
    window.addEventListener('popstate', onPopState);
    return () => window.removeEventListener('popstate', onPopState);
  }, []);

  // 全局 HTTP 401 拦截
  useEffect(() => {
    if (isDedicatedPublic) return;
    onUnauthorized((reason) => {
      setUser(null);
      setFleet(null);
      publishLiveFleet(null);
      setSelectedHostId(null);
      setShowMoreSheet(false);
      setShowLogoutDialog(false);
      setLoginErr(reason || '会话已过期，请重新登录');
    });
    return () => onUnauthorized(null);
  }, [isDedicatedPublic]);

  useEffect(() => {
    if (fleetFailCount < 2) return;
    const t = setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      setNowSec(Math.floor(Date.now() / 1000));
    }, 1000);
    return () => clearInterval(t);
  }, [fleetFailCount]);

  // ⌘K / Ctrl+K 全局命令搜索 & ⌘\ / Ctrl+\ 折叠侧栏（尊重已被子控件消费的事件）
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented) return;
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        setShowCmd((v) => !v);
      } else if ((e.metaKey || e.ctrlKey) && e.key === '\\' && !isMobile) {
        e.preventDefault();
        toggleSidebarCollapsed();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [isMobile, toggleSidebarCollapsed]);

  const { zIndex: desktopCmdZIndex, isTop: isDesktopCmdTop } = useOverlayStackEntry({
    open: !isMobile && showCmd,
    onClose: () => setShowCmd(false),
    baseZIndex: 55,
  });

  const loadFleet = useCallback(async (reason: 'initial' | 'poll' | 'manual' | 'update' = 'initial') => {
    if (reason === 'poll' && fleetInFlightRef.current > 0) return;
    const manual = reason === 'manual';
    const seq = ++fleetReqSeqRef.current;
    fleetInFlightRef.current += 1;
    if (manual) setSyncingFleet(true);
    try {
      let ov: any = null;
      if (reason === 'initial' && typeof window !== 'undefined' && window.__HM_ADMIN_BOOT__?.fleet) {
        const preFleet = window.__HM_ADMIN_BOOT__.fleet;
        window.__HM_ADMIN_BOOT__.fleet = null;
        if (!window.__HM_ADMIN_BOOT__.me) {
          window.__HM_ADMIN_BOOT__ = null;
        }
        try {
          ov = await preFleet;
        } catch {
          ov = null;
        }
      }
      if (!ov) {
        ov = await apiFetch<any>('/api/v1/fleet/overview', REVALIDATE);
      }
      if (seq !== fleetReqSeqRef.current) return;
      const now = Date.now();
      fleetUpdatedAtRef.current = now;
      setFleet(ov);
      publishLiveFleet(ov);
      setFleetFailCount(0);
      setFleetUpdatedAt(now);
      if (manual) notify.success('节点状态已同步');
    } catch {
      if (seq !== fleetReqSeqRef.current) return;
      setFleetFailCount((c) => c + 1);
      if (manual) notify.error('同步失败', '请检查控制面网络连接');
    } finally {
      fleetInFlightRef.current = Math.max(0, fleetInFlightRef.current - 1);
      if (seq === fleetReqSeqRef.current) setSyncingFleet(false);
    }
  }, []);

  const fleetUpgrade = useFleetUpgrade(Boolean(user), fleet?.hosts, loadFleet);
  const fleetPollMs = fleetUpgrade.job?.phase === 'running' ? 2500 : FLEET_POLL_INTERVAL_MS;

  const loadPasskeyStatus = useCallback(() => {
    return apiFetch<{ has_passkey: boolean; password_enabled: boolean }>('/api/v1/auth/passkey/status', { skipAuthRedirect: true })
      .then((st) => {
        if (st) {
          setPasskeyStatus({
            has_passkey: !!st.has_passkey,
            password_enabled: st.password_enabled !== false,
          });
        }
      })
      .catch(() => {});
  }, []);

  useEffect(() => {
    if (isDedicatedPublic) return;
    let active = true;
    const pkReq = loadPasskeyStatus();
    let bootMe: Promise<any> | null = null;
    if (typeof window !== 'undefined' && window.__HM_ADMIN_BOOT__?.me) {
      bootMe = window.__HM_ADMIN_BOOT__.me;
      window.__HM_ADMIN_BOOT__.me = null;
      if (!window.__HM_ADMIN_BOOT__.fleet) {
        window.__HM_ADMIN_BOOT__ = null;
      }
    }
    const meReq = bootMe
      ? bootMe.then((me) => (me ? me : apiFetch('/api/v1/auth/me', { skipAuthRedirect: true })))
      : apiFetch('/api/v1/auth/me', { skipAuthRedirect: true });
    meReq
      .then((me) => {
        if (!active) return;
        setUser(me);
        setAuthChecked(true);
        const resume = readInitialPendingNav();
        if ((!resume || resume.nav === 'overview') && !resume?.hostId) {
          void apiFetch('/api/v1/folders?kind=hosts').catch(() => {});
        }
        void loadFleet();
      })
      .catch(() => {
        if (!active) return;
        if (typeof window !== 'undefined' && window.__HM_ADMIN_BOOT__) {
          window.__HM_ADMIN_BOOT__.fleet?.catch?.(() => {});
          window.__HM_ADMIN_BOOT__ = null;
        }
        setUser(null);
        void pkReq.finally(() => {
          if (active) setAuthChecked(true);
        });
      });
    return () => {
      active = false;
    };
  }, [isDedicatedPublic, loadFleet, loadPasskeyStatus]);

  useEffect(() => {
    if (!user || isDedicatedPublic) return;
    const t = setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      void loadFleet('poll');
    }, fleetPollMs);
    const onVisibilityChange = () => {
      if (!document.hidden && Date.now() - fleetUpdatedAtRef.current >= fleetPollMs) {
        void loadFleet('poll');
      }
    };
    document.addEventListener('visibilitychange', onVisibilityChange);
    return () => {
      clearInterval(t);
      document.removeEventListener('visibilitychange', onVisibilityChange);
    };
  }, [user, isDedicatedPublic, loadFleet, fleetPollMs]);

  const toggleLightDark = useCallback(() => {
    setThemePref(lightTheme ? 'dark' : 'light');
  }, [lightTheme]);

  // 仅当 localStorage 中无用户手动保存的主题偏好时应用游客面板默认主题，且绝不写入 hm_theme
  const applyPublicDefaultTheme = useCallback((isLight: boolean) => {
    if (readStoredThemePref() !== 'system') return;
    setPublicDefaultLight(isLight);
  }, []);

  // 立即切换，让页面模块和数据请求先启动。进场动画由新页面自身负责。
  const enterPublicPreview = useCallback(() => {
    setShowMoreSheet(false);
    setPreviewPublic(true);
  }, []);

  const exitPublicPreview = useCallback(() => {
    setPreviewPublic(false);
    setPublicDefaultLight(null);
  }, []);

  const goNav = useCallback((target: NavKey) => {
    if (isServerBuildOutdated() && triggerChunkReload({ nav: target, hostId: null })) {
      return;
    }
    const leavingHostDetail = selectedHostIdRef.current !== null;
    // hm:if network
    setChinaEntry(undefined);
    // hm:end
    setNav(target);
    setSelectedHostId(null);
    setShowMoreSheet(false);
    if (leavingHostDetail && hostInHistory.current && readHistoryHostId() && !readHistorySheetId()) {
      window.history.back();
    }
  }, []);

  // hm:if network
  const openChinaTargets = useCallback((hostId?: string) => {
    goNav('settings');
    setChinaEntry(hostId ?? '');
  }, [goNav]);
  // hm:end

  const allHosts: any[] = fleet?.hosts ?? EMPTY_HOSTS;
  const hasFleet = fleet !== null;

  // 稳定 hosts 元信息引用：过滤掉 10s 实时遥测 latest/billing 抖动，避免非总览页面连锁重渲染
  const stableHostsRef = useRef<{ fp: string; value: any[] }>({ fp: '0', value: EMPTY_HOSTS });
  const stableHosts = useMemo(() => {
    const fp = buildHostsMetaFingerprint(allHosts);
    if (fp === stableHostsRef.current.fp) {
      return stableHostsRef.current.value;
    }
    stableHostsRef.current = { fp, value: allHosts };
    return allHosts;
  }, [allHosts]);

  // 仅读取 fleet.hosts 元信息的页面复用稳定 fleet 包装
  const stableMetaFleet = useMemo(
    () => (hasFleet ? { hosts: stableHosts } : null),
    [hasFleet, stableHosts]
  );

  // 稳定传给 React.memo 页面组件的回调引用，防止 cmdQuery/顶栏状态变更破坏 memo
  const handleRefreshFleetSilent = useCallback(() => {
    return loadFleet('update');
  }, [loadFleet]);
  const handleOpenAddHost = useCallback(() => setShowAddHost(true), []);
  const handleGoAlerts = useCallback(() => goNav('alerts'), [goNav]);
  const handleGoFiringAlerts = useCallback(() => {
    alertsFocusNonceRef.current += 1;
    setAlertsFocusIntent({
      subTab: 'incidents',
      incFilter: 'firing',
      nonce: alertsFocusNonceRef.current,
    });
    goNav('alerts');
  }, [goNav]);
  const handleConsumedAlertsFocus = useCallback(() => setAlertsFocusIntent(null), []);
  const handleSelectHost = useCallback((id: string) => openHostDetail(id), [openHostDetail]);
  const handleHostDeleted = useCallback(() => {
    closeHostDetail();
    void loadFleet('update');
  }, [closeHostDetail, loadFleet]);
  // hm:if network
  // hm:end

  // GlassSearch 桌面端 3 层液态水滴搜索配置
  const searchLayers = useMemo<GlassSearchLayer[]>(() => !showCmd || isMobile ? [] : [
    {
      value: 'hosts',
      label: '主机',
      icon: <Server />,
      items: stableHosts.map((x) => ({
        value: x.host.id,
        label: x.host.name,
        description: `${x.online ? '在线' : '离线'} · ${x.host.iata || (x.host.profile === 'ops-lite' ? '轻量运维' : x.host.profile === 'monitor-only' ? '仅监控' : '标准')}`,
        keywords: [x.host.iata, x.host.region, x.host.address, x.public_ipv4].filter(Boolean),
      })),
    },
    {
      value: 'pages',
      label: '页面',
      icon: <LayoutDashboard />,
      items: navItems.map((n) => ({
        value: n.id,
        label: n.label,
        description: '导航视图',
        icon: <n.icon />,
        keywords: [n.shortLabel, ...n.keywords],
      })),
    },
    {
      value: 'actions',
      label: '操作',
      icon: <Zap />,
      items: [
        { value: 'add', label: '接入新节点', description: '生成一键安装命令', icon: <Plus />, keywords: ['install', 'agent'] },
        { value: 'sync', label: '立即同步全网节点', description: '刷新 fleet 概览', icon: <RefreshCw />, keywords: ['refresh', 'reload'] },
        { value: 'theme', label: lightTheme ? '切换为深色主题' : '切换为浅色主题', description: `当前：${lightTheme ? '浅色' : '深色'}`, icon: lightTheme ? <Moon /> : <Sun />, keywords: ['dark', 'light', 'appearance'] },
        { value: 'public', label: '预览游客只读状态页', description: '打开脱敏状态门户', icon: <Eye />, keywords: ['status', 'portal'] },
        { value: 'sidebar', label: sidebarCollapsed ? '展开左侧导航栏' : '收起左侧导航栏', description: '快捷键 ⌘\\', icon: sidebarCollapsed ? <PanelLeftOpen /> : <PanelLeftClose />, keywords: ['collapse', 'layout'] },
      ],
    },
  ], [showCmd, isMobile, stableHosts, lightTheme, sidebarCollapsed]);

  const handleSearchAction = useCallback((item: { value: string }, layer: GlassSearchLayer) => {
    setShowCmd(false);
    if (layer.value === 'hosts') {
      openHostDetail(item.value);
    } else if (layer.value === 'pages') {
      goNav(item.value as NavKey);
    } else if (layer.value === 'actions') {
      if (item.value === 'add') setShowAddHost(true);
      else if (item.value === 'sync') void loadFleet('manual');
      else if (item.value === 'theme') toggleLightDark();
      else if (item.value === 'public') enterPublicPreview();
      else if (item.value === 'sidebar') toggleSidebarCollapsed();
    }
  }, [openHostDetail, goNav, loadFleet, toggleLightDark, enterPublicPreview, toggleSidebarCollapsed]);

  const finishLogin = async () => {
    const me = await apiFetch('/api/v1/auth/me', { skipAuthRedirect: true });
    if (!me) throw new Error('未能确认登录状态，请重试');
    setLogoutUnconfirmed(false);
    setUser(me);
    setLoginPwd('');
    setFleetFailCount(0);
    void loadFleet('update');
  };

  const doFormSubmitLogin = async (e: React.FormEvent) => {
    e.preventDefault();
    if (loginInFlightRef.current || loginPending || passkeyPending) return;
    if (!loginUser.trim() || !loginPwd) {
      setLoginErr(!loginUser.trim() ? '请输入管理员账号' : '请输入密码');
      return;
    }
    loginInFlightRef.current = true;
    setLoginErr('');
    setLoginPending(true);
    try {
      await apiFetch('/api/v1/auth/login', {
        method: 'POST',
        skipAuthRedirect: true,
        body: JSON.stringify({ username: loginUser.trim(), password: loginPwd }),
      });
      await finishLogin();
    } catch (ex: any) {
      setLoginErr(ex?.message || '登录失败，请检查账号或密码');
    } finally {
      loginInFlightRef.current = false;
      setLoginPending(false);
    }
  };

  const handlePasskeyLoginClick = async () => {
    if (loginInFlightRef.current || passkeyPending || loginPending) return;
    loginInFlightRef.current = true;
    setLoginErr('');
    setPasskeyPending(true);
    try {
      await loginWithPasskey();
      await finishLogin();
    } catch (ex: any) {
      setLoginErr(ex?.message || 'Passkey 登录失败');
    } finally {
      loginInFlightRef.current = false;
      setPasskeyPending(false);
    }
  };

  const retryServerLogout = useCallback(async () => {
    setLogoutRetrying(true);
    try {
      const res = await apiFetch<{ ok?: boolean }>('/api/v1/auth/logout', {
        method: 'POST',
        skipAuthRedirect: true,
      });
      if (!isLogoutResponseConfirmed(res)) {
        throw new Error('服务端未返回有效退出确认');
      }
      setLogoutUnconfirmed(false);
      notify.success('服务端会话已确认退出');
    } catch {
      setLogoutUnconfirmed(true);
      notify.warning('服务端退出仍未确认', '请检查网络连接或服务端响应后重试');
    } finally {
      setLogoutRetrying(false);
    }
  }, []);

  const doLogout = async () => {
    let serverConfirmed = false;
    try {
      const res = await apiFetch<{ ok?: boolean }>('/api/v1/auth/logout', {
        method: 'POST',
        skipAuthRedirect: true,
      });
      serverConfirmed = isLogoutResponseConfirmed(res);
    } catch {
      serverConfirmed = false;
    } finally {
      setShowMoreSheet(false);
      setShowLogoutDialog(false);
      setUser(null);
      setFleet(null);
      publishLiveFleet(null);
      setSelectedHostId(null);
      setLoginErr('');
      setPasswordExpanded(false);
      setLogoutUnconfirmed(!serverConfirmed);
      void loadPasskeyStatus();
      if (serverConfirmed) {
        notify.info('已安全退出登录');
      } else {
        notify.warning(
          '本机界面已锁定，服务端退出未确认',
          '服务端登出请求失败，原会话可能仍有效，请点击重试退出。',
          { label: '重试退出', onAction: retryServerLogout }
        );
      }
    }
  };

  const ThemeIcon = lightTheme ? Moon : Sun;
  const themeToggleLabel = lightTheme ? '切换为深色主题' : '切换为浅色主题';

  const cmdContainerRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!showCmd || isMobile) {
      setDesktopCmdQuery('');
      return;
    }
    const prevFocused = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const container = cmdContainerRef.current;
    if (!container) return;
    // 首次打开需等待搜索模块挂载，焦点不能落在随后会被替换的加载占位上。
    const focusSearch = () => {
      const input = container.querySelector<HTMLInputElement>('input:not(:disabled)');
      if (!input) return false;
      if (document.activeElement === prevFocused || document.activeElement === document.body) {
        input.focus({ preventScroll: true });
      }
      return true;
    };
    const ready = new MutationObserver(() => {
      if (focusSearch()) ready.disconnect();
    });
    if (!focusSearch()) ready.observe(container, { childList: true, subtree: true });

    const selector =
      'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';
    const onTabKey = (e: KeyboardEvent) => {
      if (e.key !== 'Tab' || !isDesktopCmdTop()) return;
      const box = cmdContainerRef.current;
      if (!box) return;
      // 与 Sheet 保持一致：放行位于 Top-Layer Liquid Glass Popover / Menu / GlassDialog 的焦点漫游
      if (hasOpenTopLayerGlassOverlay(box)) return;
      const activeEl = document.activeElement;
      if (
        activeEl instanceof HTMLElement &&
        (activeEl.closest('[data-glass-popup]') ||
          activeEl.closest('dialog[open]') ||
          activeEl.closest('[role="alertdialog"]'))
      ) {
        return;
      }
      const focusables = Array.from(box.querySelectorAll<HTMLElement>(selector)).filter(
        (el) => el.offsetParent !== null
      );
      if (focusables.length === 0) return;
      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      if (e.shiftKey) {
        if (
          document.activeElement === first ||
          document.activeElement === box ||
          !box.contains(document.activeElement)
        ) {
          e.preventDefault();
          last.focus();
        }
      } else if (
        document.activeElement === last ||
        document.activeElement === box ||
        !box.contains(document.activeElement)
      ) {
        e.preventDefault();
        first.focus();
      }
    };
    document.addEventListener('keydown', onTabKey);
    return () => {
      ready.disconnect();
      document.removeEventListener('keydown', onTabKey);
      if (prevFocused && prevFocused.isConnected) {
        try {
          prevFocused.focus({ preventScroll: true });
        } catch {
          // ignore
        }
      }
    };
  }, [showCmd, isMobile, isDesktopCmdTop]);

  const toaster = <LazyToasterHost />;

  if (isDedicatedPublic) {
    return (
      <>
        {toaster}
        <Suspense fallback={<AppSplashLoader title="HostMoon Status" subtitle="正在加载状态页…" />}>
          <PublicPortal
            lightTheme={lightTheme}
            onToggleTheme={toggleLightDark}
            onApplyDefaultTheme={applyPublicDefaultTheme}
          />
        </Suspense>
      </>
    );
  }

  if (previewPublic) {
    return (
      <>
        {toaster}
        <Suspense fallback={<AppSplashLoader title="HostMoon Status" subtitle="正在加载游客预览…" />}>
          <PublicPortal
            previewMode
            onExitPreview={exitPublicPreview}
            lightTheme={lightTheme}
            onToggleTheme={toggleLightDark}
            onApplyDefaultTheme={applyPublicDefaultTheme}
          />
        </Suspense>
      </>
    );
  }

  if (!authChecked) {
    return (
      <>
        {toaster}
        <AppSplashLoader subtitle="正在连接 HostMoon…" />
      </>
    );
  }

  /* ============================================================================
   * 登录与公开状态页入口
   * ============================================================================ */
  if (!user) {
    const canPasskey = passkeyStatus.has_passkey && isPasskeySupported();
    const passwordEnabled = passkeyStatus.password_enabled;
    const showPasswordForm = passwordEnabled && (!canPasskey || passwordExpanded);

    return (
      <>
        {toaster}
        <div className="hm-sign-in">
          <div className="hm-sign-in-art" aria-hidden="true" />
          <div className="hm-sign-in-theme">
            <GlassButton
              size="md"
              pull={false}
              onClick={toggleLightDark}
              aria-label={themeToggleLabel}
              title={themeToggleLabel}
              className="w-10 !px-0"
            >
              <ThemeIcon />
            </GlassButton>
          </div>
          <div className="hm-sign-in-panel">
            <div className="hm-sign-in-body">
              <div className="hm-sign-in-brand">
                <BrandLogo className="size-12 sm:size-14" />
                <h1>HostMoon</h1>
              </div>

              {logoutUnconfirmed && (
                <div
                  role="status"
                  className="px-3.5 py-2.5 rounded-2xl bg-hm-caution/14 border border-hm-caution/32 text-hm-warn dark:text-[#FFD60A] text-xs flex items-center justify-between gap-2"
                >
                  <span className="leading-snug">本机界面已锁定，服务端退出未确认</span>
                  <button
                    type="button"
                    disabled={logoutRetrying}
                    onClick={() => void retryServerLogout()}
                    className="hm-pill-btn h-7 px-2.5 text-[11px] font-semibold shrink-0"
                  >
                    {logoutRetrying ? '重试中…' : '重试退出'}
                  </button>
                </div>
              )}

              {loginErr && (
                <div
                  role="alert"
                  className="px-3.5 py-2.5 rounded-2xl bg-hm-negative/12 border border-hm-negative/28 text-hm-error dark:text-[#FF8A80] text-xs font-medium text-center leading-relaxed"
                >
                  {loginErr}
                </div>
              )}

              {/* Passkey 主登录（一体式液态按钮 + 色彩波纹转场） */}
              {canPasskey && (
                <div className="flex flex-col gap-3">
                  <GlassButton
                    size="lg"
                    material="tinted"
                    aria-label="使用 Passkey 登录"
                    icon={passkeyPending ? <RefreshCw className="animate-spin" /> : <Fingerprint />}
                    iconPosition="start"
                    disabled={passkeyPending || loginPending}
                    onClick={() => void handlePasskeyLoginClick()}
                    className="w-full justify-center hm-primary"
                  >
                    {passkeyPending ? '正在验证 Passkey…' : '使用 Passkey 登录'}
                  </GlassButton>

                  {passwordEnabled && (
                    <GlassButton
                      size="md"
                      pull={false}
                      aria-expanded={passwordExpanded}
                      icon={<ChevronDown className={`transition-transform duration-200 ${passwordExpanded ? 'rotate-180' : ''}`} />}
                      onClick={() => {
                        setPasswordExpanded((v) => !v);
                        setLoginErr('');
                      }}
                      className="w-full"
                    >
                      {passwordExpanded ? '收起密码登录' : '使用账号密码登录'}
                    </GlassButton>
                  )}
                </div>
              )}

              {/* 账号密码表单（GlassInput + Field 错误摇晃） */}
              {showPasswordForm ? (
                <form ref={loginFormRef} onSubmit={doFormSubmitLogin} className="hm-sign-in-form">
                  <div className="hm-sign-in-fields">
                    <Field name="username" invalid={Boolean(loginErr && !loginUser.trim())}>
                      <FieldLabel>
                        管理员账号
                      </FieldLabel>
                      <GlassInput
                        size="lg"
                        value={loginUser}
                        onValueChange={(v) => {
                          setLoginUser(v);
                          if (loginErr) setLoginErr('');
                        }}
                        required
                        clearLabel="清空账号"
                        autoComplete="username webauthn"
                        autoCapitalize="none"
                        autoCorrect="off"
                        spellCheck={false}
                        enterKeyHint="next"
                        start={<User className="size-4" />}
                        className="w-full"
                      />
                      <GlassInputError match="valueMissing">请输入管理员账号</GlassInputError>
                    </Field>

                    <Field name="password" invalid={Boolean(loginErr)}>
                      <FieldLabel>
                        密码
                      </FieldLabel>
                      <GlassInput
                        size="lg"
                        type="password"
                        value={loginPwd}
                        onValueChange={(v) => {
                          setLoginPwd(v);
                          if (loginErr) setLoginErr('');
                        }}
                        required
                        clearLabel="清空密码"
                        autoComplete="current-password"
                        enterKeyHint="go"
                        placeholder="首次安装见 bootstrap-admin.txt"
                        start={<Lock className="size-4" />}
                        className="w-full"
                      />
                      <GlassInputError match="valueMissing">请输入管理员密码</GlassInputError>
                    </Field>
                  </div>

                  {canPasskey ? (
                    <GlassButton
                      type="submit"
                      size="lg"
                      material="tinted"
                      disabled={loginPending || passkeyPending}
                      className="w-full bg-neutral-900 text-white dark:bg-white dark:text-neutral-950"
                    >
                      {loginPending ? '正在登录…' : '登录管理台'}
                    </GlassButton>
                  ) : (
                    <GlassButton
                      type="submit"
                      size="lg"
                      material="tinted"
                      aria-label="登录管理台"
                      icon={loginPending ? <RefreshCw className="animate-spin" /> : <ArrowRight />}
                      iconPosition={loginPending ? 'start' : 'end'}
                      disabled={loginPending || passkeyPending}
                      className="w-full justify-center hm-primary"
                    >
                      {loginPending ? '正在登录…' : '登录管理台'}
                    </GlassButton>
                  )}
                </form>
              ) : !canPasskey && !passwordEnabled ? (
                <div className="p-3.5 rounded-2xl bg-hm-caution/12 border border-hm-caution/30 text-hm-warn text-xs text-center leading-relaxed">
                  当前已启用纯 Passkey 登录，请在支持 Passkey 的 HTTPS 浏览器下访问。
                </div>
              ) : null}

              <button type="button" className="hm-portal-shortcut" onClick={enterPublicPreview}>
                <Eye className="size-4" />
                前往公开只读状态页
                <ChevronRight className="size-3.5" />
              </button>
            </div>
          </div>
        </div>
      </>
    );
  }

  /* ============================================================================
   * 管理端导航与各页面入口
   * ============================================================================ */
  const selectedHost = selectedHostId ? allHosts.find((x) => x.host?.id === selectedHostId) : null;
  let customHeader = '';
  // hm:if network
  if (nav === 'network' && !selectedHostId) customHeader = 'hm-network-layout';
  // hm:end
  const currentNavItem = navById[nav];
  const currentSection = selectedHostId ? 'overview' : nav;
  const firingAlerts = Number(fleet?.firing_alerts || 0);

  const trimmedCmdQuery = showCmd && isMobile ? cmdQuery.trim().toLowerCase() : '';
  const cmdNavMatches = showCmd && isMobile
    ? navItems.filter(
        (n) => !trimmedCmdQuery || n.label.toLowerCase().includes(trimmedCmdQuery) || n.shortLabel.toLowerCase().includes(trimmedCmdQuery)
      )
    : [];
  const cmdMatches = showCmd && isMobile
    ? stableHosts.filter((x) =>
        !trimmedCmdQuery || `${x.host.name} ${x.host.iata}`.toLowerCase().includes(trimmedCmdQuery)
      )
    : [];
  const staleSec = fleetUpdatedAt > 0 ? Math.max(0, nowSec - Math.floor(fleetUpdatedAt / 1000)) : 0;

  const onlineHostCount = Number(fleet?.online_hosts ?? allHosts.filter((x) => x.online).length);
  const totalHostCount = Number(fleet?.total_hosts ?? allHosts.length);

  return (
    <DirectSSHProvider>
      {toaster}
      <div className="min-h-dvh flex">
        <NavigationRail
          current={currentSection}
          collapsed={sidebarCollapsed}
          toggle={toggleSidebarCollapsed}
          online={onlineHostCount}
          total={totalHostCount}
          firingAlerts={firingAlerts}
          actor={user.actor}
          displayName={formatActorLabel(user.actor)}
          onSelectNav={goNav}
          openPublic={enterPublicPreview}
          logout={() => setShowLogoutDialog(true)}
        />

        {/* 主内容列：按 isMobile 条件挂载当前顶栏，避免隐藏顶栏中的 WebGL2 GlassLayer 持续注册与遍历 */}
        <div className={`flex-1 flex flex-col min-w-0 ${customHeader}`}>
          {!isMobile ? (
          <header
            className="@container/topbar hm-chrome-bar flex items-center justify-between gap-2.5 lg:gap-4 h-[calc(var(--hm-topbar-h)+var(--hm-safe-t))] pt-[var(--hm-safe-t)] border-b border-[var(--hm-border)] hm-page-frame sticky top-0 z-20 min-w-0"
          >
            {/* 左侧：面包屑 / 当前视图名 */}
            <div className="hm-header-title flex items-center gap-2.5 min-w-0 flex-1">
              {selectedHostId ? (
                <div className="flex items-center gap-1.5 text-[13px] min-w-0">
                  <button
                    type="button"
                    onClick={closeHostDetail}
                    className="text-[var(--hm-muted)] hover:text-hm-accent transition whitespace-nowrap font-medium shrink-0"
                  >
                    节点总览
                  </button>
                  <ChevronRight className="size-3.5 text-[var(--hm-muted)]/60 shrink-0" />
                  <span className="inline-flex items-center gap-2 font-semibold text-[var(--hm-text)] truncate min-w-0">
                    <span className={`size-2 rounded-full shrink-0 ${selectedHost?.online ? 'bg-hm-positive' : 'bg-hm-negative'}`} />
                    <span className="truncate">{selectedHost?.host?.name || '主机详情'}</span>
                  </span>
                </div>
              ) : (
                <h1 className="text-[17px] @[800px]/topbar:text-lg font-semibold tracking-tight truncate">
                  {currentNavItem.label}
                </h1>
              )}
            </div>

            {/* hm:if network */}
            {customHeader && <div ref={setNetworkHeaderHost} className="hm-network-header-slot flex-1 min-w-0" />}
            {/* hm:end */}

            {/* 全局搜索为工具区预留空间，地图模式可收窄到图标 */}
            <div className="hm-header-search min-w-[112px] w-[clamp(180px,26cqw,360px)]">
              <GlassButton
                size="md"
                pull={false}
                onClick={() => setShowCmd(true)}
                aria-label="打开全局搜索与命令面板 (⌘K)"
                className={`hm-search-trigger w-full min-w-0 !font-normal ${customHeader ? '!justify-center !px-0 @[800px]/topbar:!justify-between @[800px]/topbar:!px-3.5' : '!justify-between !px-3 @[780px]/topbar:!px-3.5'}`}
              >
                <span className="flex items-center gap-2 min-w-0 truncate text-[12.5px] @[780px]/topbar:text-[13px] text-[var(--hm-muted)]">
                  <Search className="size-3.5 shrink-0" />
                  {!customHeader && <span className="hm-search-label truncate hidden @[970px]/topbar:inline">搜索主机、页面或操作…</span>}
                  <span className={`hm-search-label truncate ${customHeader ? '' : '@[970px]/topbar:hidden'}`}>全局搜索</span>
                </span>
                <span className="hm-search-shortcut hidden @[740px]/topbar:[@media(hover:hover)_and_(pointer:fine)]:inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded-md border border-[var(--hm-border)] bg-[var(--hm-surface-solid)] text-[11px] font-mono text-[var(--hm-muted)] shrink-0">
                  <Command className="size-2.5" />K
                </span>
              </GlassButton>
            </div>

            {/* 右侧：状态胶囊 + 告警 + 40px 液态工具组 + 40px 主操作按钮（按容器宽度渐进显隐） */}
            <div className="hm-header-actions flex items-center justify-end gap-2.5 shrink-0 min-w-0">
              {totalHostCount > 0 && (selectedHostId || nav !== 'overview') && (
                <StatusPill
                  tone={fleetFailCount >= 2 || onlineHostCount < totalHostCount ? 'warn' : 'ok'}
                  dot
                  className={`hidden ${firingAlerts > 0 ? '@[1110px]/topbar:inline-flex' : '@[930px]/topbar:inline-flex'} h-7`}
                  title="实时在管主机在线统计"
                >
                  {onlineHostCount}/{totalHostCount} 在线
                </StatusPill>
              )}

              {firingAlerts > 0 && (
                <GlassButton
                  size="md"
                  tone="danger"
                  icon={<Bell />}
                  iconPosition="start"
                  onClick={handleGoFiringAlerts}
                  aria-label={`${firingAlerts} 条活跃告警，点击查看`}
                  title={`点击查看 ${firingAlerts} 条正在告警的事件`}
                  className="shrink-0 !px-2.5 @[860px]/topbar:!px-3.5"
                >
                  <span className="tabular-nums">{firingAlerts}</span>
                  <span className="hidden @[860px]/topbar:inline"> 告警</span>
                </GlassButton>
              )}

              <GlassButtonGroup size="md" material="clear" aria-label="快捷工具" className="shrink-0">
                <GlassButtonGroupItem
                  className="w-8 !px-0"
                  aria-label="同步全网节点状态"
                  title="同步全网节点状态"
                  disabled={syncingFleet}
                  onClick={() => {
                    if (isServerBuildOutdated() && triggerChunkReload()) return;
                    void loadFleet('manual');
                  }}
                >
                  <RefreshCw className={syncingFleet ? 'animate-spin' : ''} />
                </GlassButtonGroupItem>
                <GlassButtonGroupSeparator />
                <GlassButtonGroupItem
                  aria-label={themeToggleLabel}
                  title={themeToggleLabel}
                  onClick={toggleLightDark}
                  className="w-8 !px-0"
                >
                  <ThemeIcon />
                </GlassButtonGroupItem>
              </GlassButtonGroup>

              {nav === 'overview' && !selectedHostId && (
                <GlassButton
                  size="md"
                  material="tinted"
                  icon={<Plus />}
                  iconPosition="start"
                  onClick={() => setShowAddHost(true)}
                  aria-label="接入节点"
                  title="接入节点"
                  className="shrink-0 whitespace-nowrap hm-primary !px-2.5 @[700px]/topbar:!px-4"
                >
                  <span className="hidden @[700px]/topbar:inline">接入节点</span>
                </GlassButton>
              )}
            </div>
          </header>
          ) : (
          <header
            className="hm-chrome-bar hm-page-frame sticky top-0 z-20 border-b border-[var(--hm-border)]"
            style={{
              paddingTop: 'var(--hm-safe-t)',
            }}
          >
            <div className="h-[var(--hm-topbar-h)] flex items-center justify-between gap-2">
              {selectedHostId ? (
                <div className="flex items-center gap-1.5 min-w-0 flex-1">
                  <GlassButton
                    size="sm"
                    icon={<ChevronLeft />}
                    iconPosition="start"
                    onClick={closeHostDetail}
                    aria-label="返回节点总览"
                    className="!px-3"
                  >
                    总览
                  </GlassButton>
                  <span className="text-sm font-semibold text-[var(--hm-text)] truncate min-w-0 pl-1">
                    {selectedHost?.host?.name || '主机详情'}
                  </span>
                </div>
              ) : (
                <div className="hm-header-title flex items-center gap-2.5 min-w-0 flex-1">
                  <BrandLogo className="w-7 h-7" />
                  <h1 className="text-base font-semibold tracking-tight text-[var(--hm-text)] truncate">
                    {currentNavItem.label}
                  </h1>
                </div>
              )}

              {/* hm:if network */}
              {customHeader && <div ref={setNetworkHeaderHost} className="hm-network-header-slot flex-1 min-w-0" />}
              {/* hm:end */}
              <div className="flex items-center gap-2 shrink-0">
                <GlassButton
                  size="md"
                  onClick={() => setShowCmd(true)}
                  aria-label="快速搜索主机或功能"
                  className="w-10 !px-0"
                >
                  <Search />
                </GlassButton>
                {nav === 'overview' && !selectedHostId && (
                  <GlassButton
                    size="md"
                    material="tinted"
                    onClick={() => setShowAddHost(true)}
                    aria-label="接入节点"
                    className="w-10 !px-0 hm-primary"
                  >
                    <Plus />
                  </GlassButton>
                )}
              </div>
            </div>
          </header>
          )}

          {/* 连续轮询失败数据过期条 */}
          {fleetFailCount >= 2 && (
            <div
              className="sticky z-[15] bg-hm-caution/14 border-b border-hm-caution/32 hm-page-frame py-2 flex items-center justify-between gap-3 text-xs text-hm-warn dark:text-[#FFD60A] backdrop-blur-xl"
              style={{ top: 'var(--hm-sticky-top)' }}
            >
              <span className="flex items-center gap-2 min-w-0">
                <AlertTriangle className="size-4 shrink-0" />
                <span className="truncate tabular-nums">
                  {isMobile
                    ? staleSec > 0
                      ? `数据已过期 ${staleSec}s`
                      : `刷新失败 (${fleetFailCount}次)`
                    : `数据刷新连续失败（${fleetFailCount} 次）${staleSec > 0 ? ` · 当前视图已过期 ${staleSec} 秒` : ''}，请检查网络或服务状态`}
                </span>
              </span>
              <GlassButton
                size="sm"
                material="clear"
                tone="warn"
                icon={<RefreshCw />}
                iconPosition="start"
                onClick={() => void loadFleet('manual')}
              >
                重试
              </GlassButton>
            </div>
          )}

          <main
            key={`${nav}:${selectedHostId || ''}`}
            data-glass-skip=""
            className="hm-page-frame hm-page-main flex-1 min-w-0 w-full pb-6 lg:pb-8 mobile:pb-[calc(var(--hm-bottom-inset)+20px)]"
          >
            <ErrorBoundary label="当前页面模块加载失败，请检查网络后重试" minHeight={320}>
              <Suspense fallback={<PageSkeleton />}>
                {/* hm:if network */}
                {!selectedHostId && nav === 'overview' && chinaTargetCount === 0 && !chinaConfigured && (
                  <ChinaSetupHint onStart={openChinaTargets} />
                )}
                {/* hm:end */}
                {selectedHostId ? (
                  <HostDetailPage
                    key={selectedHostId}
                    hostId={selectedHostId}
                    onBack={closeHostDetail}
                    onDeleted={handleHostDeleted}
                    onUpdated={handleRefreshFleetSilent}
                  />
                ) : nav === 'overview' ? (
                  <OverviewPage
                    fleet={fleet}
                    upgrade={fleetUpgrade}
                    onRefresh={handleRefreshFleetSilent}
                    onSelectHost={handleSelectHost}
                    onOpenAdd={handleOpenAddHost}
                    onGoAlerts={firingAlerts > 0 ? handleGoFiringAlerts : handleGoAlerts}
                  />
                // hm:if network
                ) : nav === 'network' ? (
                  <NetworkPage
                    headerHost={networkHeaderHost}
                    chinaTargetCount={chinaTargetCount}
                    onConfigureChinaTargets={openChinaTargets}
                    fleet={stableMetaFleet}
                    onSelectHost={handleSelectHost}
                  />
                // hm:end
                ) : nav === 'alerts' ? (
                  <AlertCenter
                    hosts={stableHosts}
                    focusIntent={alertsFocusIntent}
                    onConsumedFocus={handleConsumedAlertsFocus}
                    onRefreshFleet={handleRefreshFleetSilent}
                  />
                ) : (
                  <SettingsPage
                    // hm:if network
                    initialChinaHost={chinaEntry}
                    onChinaTargetsChange={syncChinaTargets}
                    onAddProbeHost={handleOpenAddHost}
                    // hm:end
                    fleet={stableMetaFleet}
                    onRefreshFleet={handleRefreshFleetSilent}
                    onPreviewPublic={enterPublicPreview}
                  />
                )}
              </Suspense>
            </ErrorBoundary>
          </main>
        </div>

        {/* 窄屏悬浮导航 */}
        {isMobile && (
          <MobileTabBar
            current={currentSection}
            firingAlerts={firingAlerts}
            showMoreSheet={showMoreSheet}
            onSelectNav={goNav}
            onOpenMore={() => setShowMoreSheet(true)}
          />
        )}

        {/* 移动端「更多」底部拖拽 Sheet */}
        <Sheet
          open={showMoreSheet}
          onClose={() => setShowMoreSheet(false)}
          variant="auto"
          desktop="none"
          title="更多功能"
        >
          <div className="space-y-5">
            <div className="grid grid-cols-2 gap-3">
              {moreItems.map((item) => {
                const active = !selectedHostId && nav === item.id;
                return (
                  <button
                    key={item.id}
                    type="button"
                    onClick={() => goNav(item.id)}
                    className={`min-h-[60px] p-3.5 rounded-[12px] border flex items-center justify-start gap-2.5 text-[13px] font-semibold transition active:scale-[0.98] ${
                      active
                        ? 'bg-hm-accent/14 border-hm-accent/35 text-hm-accent'
                        : 'bg-[var(--hm-surface-2)] border-[var(--hm-border)] text-[var(--hm-text)]'
                    }`}
                  >
                    <item.icon className="size-5 shrink-0" />
                    <span className="truncate max-w-full">{item.label}</span>
                  </button>
                );
              })}
            </div>

            <div className="space-y-2">
              <div className="text-xs font-medium text-[var(--hm-muted)] px-1">外观主题</div>
              <SegmentedControl
                fill
                size="md"
                aria-label="外观主题"
                value={lightTheme ? 'light' : 'dark'}
                onChange={(v) => setThemePref(v as 'light' | 'dark')}
                options={[
                  { value: 'light', label: '浅色', icon: <Sun /> },
                  { value: 'dark', label: '深色', icon: <Moon /> },
                ]}
              />
            </div>

            <div className="space-y-2.5">
              <GlassButton
                size="lg"
                icon={<Eye />}
                iconPosition="start"
                onClick={enterPublicPreview}
                className="w-full"
              >
                游客只读视图
              </GlassButton>

              <div className="rounded-[20px] border border-[var(--hm-border)] bg-[var(--hm-surface-2)] p-3.5 space-y-3">
                <div className="flex items-center justify-between gap-2 text-xs">
                  <span className="flex items-center gap-2 text-[var(--hm-muted)]">
                    <User className="size-3.5 shrink-0" />
                    当前账号
                  </span>
                  <span title={user.actor} className="font-medium text-[var(--hm-text)] truncate">
                    {formatActorLabel(user.actor)}
                  </span>
                </div>
                <GlassButton
                  size="md"
                  material="tinted"
                  icon={<LogOut />}
                  iconPosition="start"
                  onClick={() => {
                    setShowMoreSheet(false);
                    setShowLogoutDialog(true);
                  }}
                  className="w-full bg-hm-danger text-white"
                >
                  退出登录
                </GlassButton>
              </div>
            </div>
          </div>
        </Sheet>

        {/* Apple HIG 官方 GlassDialog 退出登录确认框 */}
        <ConfirmGlassDialog
          open={showLogoutDialog}
          onOpenChange={setShowLogoutDialog}
          icon={<LogOut className="text-hm-accent" />}
          title="退出管理台？"
          description={`确认退出当前账号 ${formatActorLabel(user.actor)} 吗？需要重新验证后方可继续管理节点。`}
          confirmLabel="退出登录"
          confirmVariant="solid"
          onConfirm={doLogout}
        />

        {/* 添加节点弹窗 */}
        {showAddHost && (
          <Suspense fallback={null}>
            <AddHostModal
              // hm:if network
              chinaTargetCount={chinaTargetCount}
              // hm:end
              onClose={() => setShowAddHost(false)}
              onCreated={handleRefreshFleetSilent}
            />
          </Suspense>
        )}

        {/* 全局搜索与命令面板：移动端全屏 Sheet + GlassInput；桌面端 Apple Spotlight 风格 GlassSearch（3 层液态水滴）+ DirectSSH 快捷直连 */}
        {isMobile ? (
          <Sheet
            open={showCmd}
            onClose={() => setShowCmd(false)}
            variant="full"
            desktop="none"
            title="快速跳转与搜索"
            bodyClassName="p-0"
          >
            <div className="sticky top-0 z-10 px-4 py-3 hm-chrome-bar border-b border-[var(--hm-border)]">
              <GlassInput
                size="lg"
                value={cmdQuery}
                onValueChange={setCmdQuery}
                placeholder="输入主机名称、IATA 或页面…"
                clearLabel="清空搜索"
                start={<Search className="size-4" />}
                className="w-full"
              />
            </div>

            <div className="px-4 py-4 space-y-5">
              {cmdNavMatches.length > 0 && (
                <div className="space-y-1.5">
                  <div className="text-[11px] font-semibold uppercase tracking-wider text-[var(--hm-muted)] px-1">
                    快捷页面
                  </div>
                  <div className="rounded-[18px] border border-[var(--hm-border)] bg-[var(--hm-surface)] divide-y divide-[var(--hm-border)] overflow-hidden">
                    {cmdNavMatches.map((n) => (
                      <button
                        key={n.id}
                        type="button"
                        onClick={() => {
                          goNav(n.id);
                          setShowCmd(false);
                        }}
                        className="w-full min-h-[48px] px-4 py-2.5 text-left text-sm flex items-center justify-between gap-2 text-[var(--hm-text)] active:bg-black/5 dark:active:bg-white/8"
                      >
                        <span className="flex items-center gap-3 min-w-0">
                          <n.icon className="size-4 text-hm-accent shrink-0" />
                          <span className="truncate font-medium">{n.label}</span>
                        </span>
                        <ChevronRight className="size-4 text-[var(--hm-muted)] shrink-0" />
                      </button>
                    ))}
                  </div>
                </div>
              )}

              <div className="space-y-1.5">
                <div className="text-[11px] font-semibold uppercase tracking-wider text-[var(--hm-muted)] px-1">
                  直达主机 ({cmdMatches.length})
                </div>
                {cmdMatches.length === 0 ? (
                  <div className="py-10 text-center text-sm text-[var(--hm-muted)]">无匹配主机</div>
                ) : (
                  <div className="rounded-[18px] border border-[var(--hm-border)] bg-[var(--hm-surface)] divide-y divide-[var(--hm-border)] overflow-hidden">
                    {(() => {
                      const ipPrefMap = loadHostIPFamilyMap();
                      return cmdMatches.map((x) => {
                        const selIP = resolvePreferredHostPublicIP(
                          x.host.id,
                          x.public_ipv4,
                          x.public_ipv6,
                          ipPrefMap,
                          x.host.address
                        );
                        return (
                          <div
                            key={x.host.id}
                            className="min-h-[56px] px-3.5 py-2 flex items-center justify-between gap-2"
                          >
                            <button
                              type="button"
                              onClick={() => {
                                if (x.host.id !== selectedHostId) {
                                  openHostDetail(x.host.id, { replaceFromSheet: true });
                                }
                                setShowCmd(false);
                              }}
                              className="flex-1 min-w-0 min-h-[44px] text-left flex items-center justify-between gap-2 active:opacity-80"
                            >
                              <div className="min-w-0">
                                <div className="flex items-center gap-2">
                                  <span className={`size-2 rounded-full shrink-0 ${x.online ? 'bg-hm-positive' : 'bg-[#8E8E93]'}`} />
                                  <span className="text-sm font-medium text-[var(--hm-text)] truncate">{x.host.name}</span>
                                </div>
                                <div className="text-xs font-mono text-[var(--hm-muted)] truncate pl-4 mt-0.5">
                                  {x.host.iata || (x.host.profile === 'ops-lite' ? '轻量运维' : x.host.profile === 'monitor-only' ? '仅监控' : '标准')}
                                </div>
                              </div>
                            </button>
                            <div className="shrink-0">
                              <DirectSSHButton
                                host={x.host}
                                online={x.online}
                                publicIPv4={x.public_ipv4}
                                publicIPv6={x.public_ipv6}
                                preferredFamily={selIP?.preferredFamily}
                                preferredIP={selIP?.ip}
                                size="sm"
                                onIssued={() => setShowCmd(false)}
                              />
                            </div>
                          </div>
                        );
                      });
                    })()}
                  </div>
                )}
              </div>
            </div>
          </Sheet>
        ) : (
          showCmd && (
            <div
              role="dialog"
              aria-modal="true"
              aria-label="全局快速搜索"
              style={{ zIndex: desktopCmdZIndex }}
              onClick={() => setShowCmd(false)}
              className="fixed inset-0 hm-modal-backdrop flex items-start justify-center pt-[12vh] p-4"
            >
              <div
                ref={cmdContainerRef}
                onClick={(e) => e.stopPropagation()}
                className="hm-anim-dialog w-full max-w-xl space-y-3"
              >
                {/* Liquid Glass 官方多层水滴搜索（主机 / 页面 / 操作三层，静置 2s 吐出水滴） */}
                <div className="flex items-start gap-2">
                  <Suspense
                    fallback={
                      <GlassInput
                        size="lg"
                        disabled
                        placeholder="正在加载搜索…"
                        aria-label="全局搜索"
                        clearLabel="清空搜索"
                        start={<Search className="size-4" />}
                        className="flex-1 min-w-0"
                      />
                    }
                  >
                    <GlassSearch
                      label="全局搜索"
                      placeholder="搜索主机、页面或快捷操作…"
                      layers={searchLayers}
                      limit={8}
                      arrive
                      onQueryChange={setDesktopCmdQuery}
                      onAction={handleSearchAction}
                      className="flex-1 min-w-0"
                    />
                  </Suspense>
                  <GlassButton
                    size="lg"
                    onClick={() => setShowCmd(false)}
                    aria-label="关闭搜索面板"
                    className="w-12 !px-0 shrink-0"
                  >
                    <X />
                  </GlassButton>
                </div>

                {/* 下方快捷主机直连卡（实时同步搜索关键词，采用与 GlassSearch 一致的去音标归一化） */}
                {allHosts.length > 0 && (() => {
                  const q = foldSearchText(desktopCmdQuery.trim());
                  const matchedHosts = q
                    ? allHosts
                        .filter((x) =>
                          foldSearchText(
                            `${x.host.name} ${x.host.iata || ''} ${x.host.region || ''} ${x.host.address || ''} ${x.public_ipv4 || ''}`
                          ).includes(q)
                        )
                        .sort((a, b) => {
                          const aStart = foldSearchText(String(a.host.name || '')).startsWith(q) ? 0 : 1;
                          const bStart = foldSearchText(String(b.host.name || '')).startsWith(q) ? 0 : 1;
                          if (aStart !== bStart) return aStart - bStart;
                          if (Boolean(a.online) !== Boolean(b.online)) return a.online ? -1 : 1;
                          return zhCollator.compare(String(a.host.name || ''), String(b.host.name || ''));
                        })
                    : allHosts;
                  const visibleHosts = matchedHosts.slice(0, 20);
                  const ipPrefMap = loadHostIPFamilyMap();
                  return (
                    <div className="hm-card p-3 space-y-2 max-h-[42dvh] overflow-y-auto">
                      <div className="px-2 flex items-center justify-between text-[11px] text-[var(--hm-muted)]">
                        <span className="font-semibold uppercase tracking-wider">
                          {q
                            ? `匹配主机直连 (${matchedHosts.length}${matchedHosts.length > visibleHosts.length ? `，显示前 ${visibleHosts.length}` : ''})`
                            : `快速直达主机 (${allHosts.length}${allHosts.length > visibleHosts.length ? `，输入关键词筛选全部` : ''})`}
                        </span>
                        <span className="font-mono">↑↓ 移动 · ↵ 打开 · Esc {q ? '清空' : '关闭'}</span>
                      </div>
                      {visibleHosts.length === 0 ? (
                        <div className="py-5 text-center text-xs text-[var(--hm-muted)]">
                          无匹配「{desktopCmdQuery}」的主机
                        </div>
                      ) : (
                        <div className="space-y-0.5">
                          {visibleHosts.map((x) => {
                            const selIP = resolvePreferredHostPublicIP(
                              x.host.id,
                              x.public_ipv4,
                              x.public_ipv6,
                              ipPrefMap,
                              x.host.address
                            );
                            return (
                              <div
                                key={x.host.id}
                                className="px-2.5 py-1.5 rounded-[12px] flex items-center justify-between gap-2 hover:bg-black/[0.045] dark:hover:bg-white/[0.065] transition"
                              >
                                <button
                                  type="button"
                                  onClick={() => {
                                    openHostDetail(x.host.id);
                                    setShowCmd(false);
                                  }}
                                  className="flex-1 min-w-0 text-left flex items-center justify-between gap-2 text-xs"
                                >
                                  <span className="flex items-center gap-2 min-w-0">
                                    <span className={`size-2 rounded-full shrink-0 ${x.online ? 'bg-hm-positive' : 'bg-[#8E8E93]'}`} />
                                    <span className="truncate font-medium text-[var(--hm-text)]">{x.host.name}</span>
                                  </span>
                                  <span className="font-mono text-[var(--hm-muted)] shrink-0 text-[11px]">
                                    {x.host.iata || (x.host.profile === 'ops-lite' ? '轻量运维' : x.host.profile === 'monitor-only' ? '仅监控' : '标准')}
                                  </span>
                                </button>
                                <DirectSSHButton
                                  host={x.host}
                                  online={x.online}
                                  publicIPv4={x.public_ipv4}
                                  publicIPv6={x.public_ipv6}
                                  preferredFamily={selIP?.preferredFamily}
                                  preferredIP={selIP?.ip}
                                  size="xs"
                                  onIssued={() => setShowCmd(false)}
                                />
                              </div>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  );
                })()}
              </div>
            </div>
          )
        )}
      </div>
    </DirectSSHProvider>
  );
};
