import React, { Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Plus, Search, LayoutGrid, Table as TableIcon, Cpu,
  Terminal, Folder, FolderPlus, Trash2, X, AlertTriangle, ArrowUpCircle,
  Check, Eye, EyeOff, SlidersHorizontal, MoreHorizontal, ChevronDown, ChevronRight,
  Wrench, ArrowUp, ArrowDown, ArrowUpDown
} from 'lucide-react';
import { GlassButton, GlassInput } from '@/components/ui/GlassPrimitives';
import {
  apiFetch, copyToClipboard, fmtBytes, fmtBps, fmtUptime, fmtRelativeTime,
  healthColor, hostDataStaleAt, zhCollator, zhNumericCollator
} from '../api';
import { SelectDropdown } from '../components/SelectDropdown';
import { SegmentedControl } from '../components/SegmentedControl';
import { DirectSSHButton } from '../components/DirectSSHButton';
import { lazyWithRetry } from '../components/ErrorBoundary';
import { Sheet } from '../components/ui/Sheet';
import { StatusPill, ConfirmGlassDialog, notify } from '../components/ui/GlassSurface';
import { LoadingPill, NodeCardsSkeleton } from '../components/ui/ShellLoading';
import { useIsMobile } from '../hooks/useMediaQuery';
import { loadHostIPFamilyMap, resolvePreferredHostPublicIP, saveHostIPFamilyMap } from '../utils/directSsh';
import { upgradeTargets, type useFleetUpgrade } from '../hooks/useFleetUpgrade';
import type { AgentBuildInfo } from '../utils/semver';
import { UpgradeBanner } from '../components/overview/UpgradeProgress';
import { FleetUpgradeDialog } from '../components/overview/FleetUpgradeDialog';
import {
  VIEW_PREF_KEYS,
  readPrefJSON,
  readPrefString,
  reconcileDynamicFilter,
  writePrefJSON,
  writePrefString,
} from '../utils/viewPrefs';
import { FleetSummary } from '../components/overview/FleetSummary';
import {
  HostAddress, HostCard, HostResource, getHostBillingPct, resolveHostDiskStats,
} from '../components/overview/HostCard';
import { UsageBar } from '../components/ui/UsageBar';
import '../components/overview/overview.css';

const DirectSSHBatchEnableModal = lazyWithRetry(() =>
  import('../components/DirectSSHModals').then(m => ({ default: m.DirectSSHBatchEnableModal }))
);

interface OverviewPageProps {
  fleet: any;
  upgrade: ReturnType<typeof useFleetUpgrade>;
  onRefresh: () => void;
  onSelectHost: (hostId: string) => void;
  onOpenAdd: () => void;
  onGoAlerts?: () => void;
}

type TableSortKey = 'name' | 'health' | 'cpu' | 'mem' | 'disk' | 'net' | 'billing' | 'status';

const EMPTY_HOSTS: any[] = [];
const isOpsOnlyHost = (h: any) => h.profile === 'ops-lite' || !h.modules?.metrics;
const OVERVIEW_VIEWS = ['grid', 'table'] as const;
const OVERVIEW_REGIONS = ['ALL', 'APAC', 'NA', 'EU', 'CN', 'HOME'] as const;
const OVERVIEW_PROFILES = ['monitored', 'ALL', 'full', 'ops-lite', 'monitor-only'] as const;
const OVERVIEW_TABLE_SORT_KEYS: readonly TableSortKey[] = [
  'name',
  'health',
  'cpu',
  'mem',
  'disk',
  'net',
  'billing',
  'status',
];

function parseOverviewTableSort(raw: unknown): { key: TableSortKey; dir: 'asc' | 'desc' } | null | undefined {
  if (raw === null) return null;
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const obj = raw as Record<string, unknown>;
  if (
    typeof obj.key === 'string' &&
    (OVERVIEW_TABLE_SORT_KEYS as readonly string[]).includes(obj.key) &&
    (obj.dir === 'asc' || obj.dir === 'desc')
  ) {
    return { key: obj.key as TableSortKey, dir: obj.dir };
  }
  return undefined;
}

function parseCollapsedGroups(raw: unknown): Record<string, boolean> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const next: Record<string, boolean> = {};
  for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
    if (typeof v === 'boolean' && v) next[k] = true;
  }
  return next;
}

export const OverviewPage: React.FC<OverviewPageProps> = ({
  fleet, upgrade, onRefresh, onSelectHost, onOpenAdd, onGoAlerts
}) => {
  const isMobile = useIsMobile();
  const [view, setView] = useState<'grid' | 'table'>(() =>
    readPrefString(VIEW_PREF_KEYS.OVERVIEW_VIEW, 'grid', OVERVIEW_VIEWS)
  );
  const [regionFilter, setRegionFilter] = useState<string>(() =>
    readPrefString(VIEW_PREF_KEYS.OVERVIEW_REGION_FILTER, 'ALL', OVERVIEW_REGIONS)
  );
  // 默认隐藏仅运维模式（ops-lite）节点，用户主动切换后持久化记忆，下次打开保持上次状态
  const [profileFilter, setProfileFilter] = useState<string>(() =>
    readPrefString(VIEW_PREF_KEYS.OVERVIEW_PROFILE_FILTER, 'monitored', OVERVIEW_PROFILES)
  );
  const [folderFilter, setFolderFilter] = useState<string>(() =>
    readPrefString(VIEW_PREF_KEYS.OVERVIEW_FOLDER_FILTER, 'ALL')
  );
  const [statusFilter, setStatusFilter] = useState<'ALL' | 'abnormal'>('ALL');
  const [q, setQ] = useState('');

  // PC 运维工具弹出菜单与表格排序状态
  const [opsMenuOpen, setOpsMenuOpen] = useState(false);
  const opsMenuRef = useRef<HTMLDivElement>(null);
  const [tableSort, setTableSort] = useState<{ key: TableSortKey; dir: 'asc' | 'desc' } | null>(() =>
    readPrefJSON(VIEW_PREF_KEYS.OVERVIEW_TABLE_SORT, null, parseOverviewTableSort)
  );

  // 移动端筛选 / 更多操作 / 错误提示 Sheet 与分组折叠状态
  const [showFilterSheet, setShowFilterSheet] = useState(false);
  const [showMoreSheet, setShowMoreSheet] = useState(false);
  const [collapsedGroups, setCollapsedGroups] = useState<Record<string, boolean>>(() =>
    readPrefJSON(VIEW_PREF_KEYS.OVERVIEW_COLLAPSED_GROUPS, {}, parseCollapsedGroups)
  );
  const [hostErrorModal, setHostErrorModal] = useState<{
    hostName: string;
    title: string;
    message: string;
  } | null>(null);

  // 分组管理状态
  const [folders, setFolders] = useState<any[]>([]);
  const [foldersLoaded, setFoldersLoaded] = useState(false);
  const [showFolderModal, setShowFolderModal] = useState(false);
  const [newFolderName, setNewFolderName] = useState('');
  const [folderBusy, setFolderBusy] = useState(false);
  const [folderErr, setFolderErr] = useState('');
  const [confirmDeleteFolder, setConfirmDeleteFolder] = useState<any | null>(null);

  // 全网免 SSH 在线滚动升级与批量开启直连 SSH
  const [serverBuild, setServerBuild] = useState<AgentBuildInfo>({});
  const { version: serverVer = '', agent_modules: targetModules } = serverBuild;
  const [upgradeOpen, setUpgradeOpen] = useState(false);
  const [showBatchSSH, setShowBatchSSH] = useState(false);

  // 公网 IP 展示：统一页面脱敏开关、单节点 IPv4/IPv6 切换状态与复制反馈
  const [maskIPs, setMaskIPs] = useState<boolean>(() => {
    try {
      return localStorage.getItem('hm_mask_public_ip') === '1';
    } catch {
      return false;
    }
  });
  const [hostIPFamily, setHostIPFamily] = useState<Record<string, 'v4' | 'v6'>>(() => loadHostIPFamilyMap());
  const [copiedIPHostId, setCopiedIPHostId] = useState<string>('');

  const toggleMaskIPs = () => {
    setMaskIPs((prev) => {
      const next = !prev;
      try {
        localStorage.setItem('hm_mask_public_ip', next ? '1' : '0');
      } catch {
        // 忽略存储受限异常
      }
      return next;
    });
  };

  const toggleHostIPFamily = useCallback((e: React.MouseEvent, hostId: string, curFamily: 'v4' | 'v6', hasBoth: boolean) => {
    e.stopPropagation();
    if (!hasBoth) return;
    setHostIPFamily((prev) => {
      const next: Record<string, 'v4' | 'v6'> = { ...prev, [hostId]: curFamily === 'v4' ? 'v6' : 'v4' };
      saveHostIPFamilyMap(next);
      return next;
    });
    setCopiedIPHostId((cur) => (cur === hostId ? '' : cur));
  }, []);

  const handleCopyHostIP = useCallback(async (e: React.MouseEvent, hostId: string, ip: string) => {
    e.stopPropagation();
    if (!ip) return;
    const ok = await copyToClipboard(ip);
    if (ok) {
      setCopiedIPHostId(hostId);
      notify.success('已复制公网 IP', maskIPs ? undefined : ip);
      setTimeout(() => {
        setCopiedIPHostId((cur) => (cur === hostId ? '' : cur));
      }, 1600);
    } else {
      notify.error('复制失败', '请检查浏览器剪贴板权限');
    }
  }, [maskIPs]);

  const loadFolders = async () => {
    try {
      const res = await apiFetch<any[]>('/api/v1/folders?kind=hosts');
      setFolders(res || []);
      setFoldersLoaded(true);
    } catch {
      // 分组拉取失败不阻断节点展示
    }
  };

  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.OVERVIEW_VIEW, view);
  }, [view]);

  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.OVERVIEW_REGION_FILTER, regionFilter);
  }, [regionFilter]);

  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.OVERVIEW_PROFILE_FILTER, profileFilter);
  }, [profileFilter]);

  useEffect(() => {
    writePrefString(VIEW_PREF_KEYS.OVERVIEW_FOLDER_FILTER, folderFilter);
  }, [folderFilter]);

  useEffect(() => {
    writePrefJSON(VIEW_PREF_KEYS.OVERVIEW_TABLE_SORT, tableSort);
  }, [tableSort]);

  useEffect(() => {
    writePrefJSON(VIEW_PREF_KEYS.OVERVIEW_COLLAPSED_GROUPS, collapsedGroups);
  }, [collapsedGroups]);

  // 分组列表加载完成后，若持久化记忆的分组已被删除则安全回退「全部分组」
  useEffect(() => {
    if (!foldersLoaded) return;
    const validIds = folders.map((f) => String(f.id));
    setFolderFilter((prev) => reconcileDynamicFilter(prev, validIds, 'ALL', ['ALL', 'UNGROUPED']));
  }, [foldersLoaded, folders]);

  useEffect(() => {
    loadFolders();
    apiFetch<AgentBuildInfo>('/api/v1/system/info')
      .then((info) => {
        if (info?.version) setServerBuild(info);
      })
      .catch(() => {});
  }, []);

  useEffect(() => {
    if (!opsMenuOpen) return;
    const onMouseDown = (e: MouseEvent) => {
      if (opsMenuRef.current && !opsMenuRef.current.contains(e.target as Node)) {
        setOpsMenuOpen(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpsMenuOpen(false);
    };
    document.addEventListener('mousedown', onMouseDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onMouseDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [opsMenuOpen]);

  const targets = useMemo(
    () => upgradeTargets(fleet?.hosts, serverVer, targetModules),
    [fleet?.hosts, serverVer, targetModules]
  );
  const showUpgradeEntry = targets.size > 0 || !!upgrade.job;
  const upgradeLabel = upgrade.job
    ? upgrade.job.phase === 'running' ? '查看升级进度' : '查看升级结果'
    : `升级全部节点 (${targets.size})`;

  const createFolder = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!newFolderName.trim() || folderBusy) return;
    setFolderErr('');
    setFolderBusy(true);
    try {
      const createdName = newFolderName.trim();
      await apiFetch('/api/v1/folders', {
        method: 'POST',
        body: JSON.stringify({ kind: 'hosts', name: createdName, sort_order: folders.length }),
      });
      setNewFolderName('');
      notify.success(`已新建分组「${createdName}」`);
      await loadFolders();
      onRefresh();
    } catch (ex: any) {
      setFolderErr(ex.message || '创建分组失败');
    } finally {
      setFolderBusy(false);
    }
  };

  const executeDeleteFolder = async (f: any) => {
    setFolderErr('');
    try {
      await apiFetch(`/api/v1/folders/${f.id}`, { method: 'DELETE' });
      if (folderFilter === f.id) setFolderFilter('ALL');
      notify.success(`已删除分组「${f.name}」`, '组内主机已移至未分组');
      await loadFolders();
      onRefresh();
    } catch (ex: any) {
      setFolderErr(ex.message || '删除分组失败');
      notify.error('删除分组失败', ex.message || '请稍后重试');
      throw ex;
    }
  };

  const deleteFolder = (f: any) => {
    setConfirmDeleteFolder(f);
  };

  const folderNameMap = useMemo(() => {
    const m = new Map<string, string>();
    folders.forEach((f) => m.set(f.id, f.name));
    return m;
  }, [folders]);

  const hosts: any[] = fleet?.hosts || EMPTY_HOSTS;
  const [ageCheck, setAgeCheck] = useState(0);
  // 卡片、表格和筛选共用同一时刻的状态。只在下一批样本到期时唤醒，无需逐卡定时。
  const { staleIds, abnormalIds, nextExpiry } = useMemo(() => {
    const staleIds = new Set<string>();
    const abnormalIds = new Set<string>();
    let nextExpiry = Infinity;
    const now = Date.now();
    for (const { host, latest, online } of hosts) {
      const deadline = isOpsOnlyHost(host) ? Infinity : hostDataStaleAt(latest?.ts_ms);
      const stale = !online || now >= deadline;
      if (stale) staleIds.add(host.id);
      else nextExpiry = Math.min(nextExpiry, deadline);
      if (stale || host.inbound_error || host.ssh_error) abnormalIds.add(host.id);
    }
    return { staleIds, abnormalIds, nextExpiry };
  }, [hosts, ageCheck]);
  useEffect(() => {
    if (!Number.isFinite(nextExpiry)) return;
    const delay = Math.min(2_147_483_647, Math.max(100, nextExpiry - Date.now()));
    const timer = window.setTimeout(() => setAgeCheck(tick => tick + 1), delay);
    return () => window.clearTimeout(timer);
  }, [nextExpiry, ageCheck]);
  const abnormalHostsCount = abnormalIds.size;

  const { filtered, hiddenOpsLiteCount } = useMemo(() => {
    const search = q.trim() ? q.toLowerCase() : '';
    let hidden = 0;
    const items = hosts.filter((item) => {
      const h = item.host;
      if (statusFilter === 'abnormal' && !abnormalIds.has(h.id)) return false;
      if (regionFilter !== 'ALL' && (h.region || 'OTHER') !== regionFilter) return false;
      if (profileFilter !== 'ALL' && profileFilter !== 'monitored' && h.profile !== profileFilter) return false;
      if (folderFilter === 'UNGROUPED' && h.folder_id) return false;
      if (folderFilter !== 'ALL' && folderFilter !== 'UNGROUPED' && h.folder_id !== folderFilter) return false;
      if (search) {
        const fName = folderNameMap.get(h.folder_id) || '';
        if (!`${h.name} ${h.iata} ${h.address} ${item.public_ipv4 || ''} ${item.public_ipv6 || ''} ${fName} ${(h.tags || []).join(' ')}`.toLowerCase().includes(search)) return false;
      }
      if (profileFilter === 'monitored' && statusFilter !== 'abnormal' && isOpsOnlyHost(h)) {
        hidden++;
        return false;
      }
      return true;
    });
    return { filtered: items, hiddenOpsLiteCount: hidden };
  }, [hosts, abnormalIds, statusFilter, regionFilter, profileFilter, folderFilter, q, folderNameMap]);

  const toggleTableSort = (key: TableSortKey) => {
    setTableSort((prev) => {
      const defaultDir: 'asc' | 'desc' = key === 'name' ? 'asc' : 'desc';
      if (!prev || prev.key !== key) return { key, dir: defaultDir };
      if (prev.dir === defaultDir) return { key, dir: defaultDir === 'asc' ? 'desc' : 'asc' };
      return null;
    });
  };

  const sortedTableHosts = useMemo(() => {
    if (isMobile || view !== 'table' || !tableSort) return filtered;
    const { key, dir } = tableSort;
    const mul = dir === 'asc' ? 1 : -1;

    const extractNum = (item: any): number | null => {
      const h = item.host;
      const lat = item.latest;
      const bill = item.billing;
      const isLite = isOpsOnlyHost(h);
      switch (key) {
        case 'health':
          return !isLite && typeof lat?.health_score === 'number' ? lat.health_score : null;
        case 'cpu':
          return !isLite && typeof lat?.cpu_used_pct === 'number' ? lat.cpu_used_pct : null;
        case 'mem':
          return !isLite && typeof lat?.mem_used_pct === 'number' ? lat.mem_used_pct : null;
        case 'disk': {
          if (isLite || !lat) return null;
          const d = resolveHostDiskStats(lat);
          return d.usedPct;
        }
        case 'net':
          return !isLite && lat ? (lat.net_tx_bps || 0) + (lat.net_rx_bps || 0) : null;
        case 'billing':
          return bill && typeof bill.billed_bytes === 'number' ? bill.billed_bytes : null;
        case 'status': {
          const stale = staleIds.has(h.id);
          const hasErr = Boolean(h.inbound_error || h.ssh_error);
          // 3=正常在线, 2=在线但有错误, 1=在线数据陈旧, 0=离线
          const rank = !item.online ? 0 : stale ? 1 : hasErr ? 2 : 3;
          const uptime = typeof lat?.uptime_sec === 'number' ? Math.min(lat.uptime_sec, 1e9) : 0;
          return rank * 1e10 + uptime;
        }
        default:
          return null;
      }
    };

    return [...filtered].sort((a, b) => {
      if (key === 'name') {
        const cmp = zhNumericCollator.compare(String(a.host?.name || ''), String(b.host?.name || ''));
        if (cmp !== 0) return cmp * mul;
        return Number(Boolean(b.online)) - Number(Boolean(a.online));
      }
      const va = extractNum(a);
      const vb = extractNum(b);
      if (va === null && vb === null) {
        return zhCollator.compare(String(a.host?.name || ''), String(b.host?.name || ''));
      }
      if (va === null) return 1;
      if (vb === null) return -1;
      if (va !== vb) return (va - vb) * mul;
      return zhCollator.compare(String(a.host?.name || ''), String(b.host?.name || ''));
    });
  }, [filtered, tableSort, view, isMobile, staleIds]);

  const regionOptions = OVERVIEW_REGIONS.map(value => ({
    value, label: value === 'ALL' ? '全部地区' : value, compactLabel: value === 'ALL' ? '全部' : value,
  }));
  const activeFilterCount = (folderFilter !== 'ALL' ? 1 : 0) + (profileFilter !== 'monitored' ? 1 : 0);

  const mobileGroupedSections = useMemo(() => {
    if (!isMobile) return [];
    const useGrouped = folders.length > 0 && folderFilter === 'ALL';
    if (!useGrouped) {
      return [{ id: '__all__', name: '', items: filtered, showHeader: false }];
    }
    const buckets = new Map<string, any[]>();
    for (const item of filtered) {
      const fid = item.host?.folder_id && folderNameMap.has(item.host.folder_id) ? item.host.folder_id : '__ungrouped__';
      const arr = buckets.get(fid) || [];
      arr.push(item);
      buckets.set(fid, arr);
    }
    const sections: Array<{ id: string; name: string; items: any[]; showHeader: boolean }> = [];
    for (const f of folders) {
      const list = buckets.get(f.id);
      if (list && list.length > 0) {
        sections.push({ id: f.id, name: f.name, items: list, showHeader: true });
      }
    }
    const ungrouped = buckets.get('__ungrouped__');
    if (ungrouped && ungrouped.length > 0) {
      sections.push({ id: '__ungrouped__', name: '未分组', items: ungrouped, showHeader: true });
    }
    return sections;
  }, [isMobile, folders, folderFilter, filtered, folderNameMap]);

  const toggleGroupCollapsed = (groupId: string) => {
    setCollapsedGroups((prev) => ({ ...prev, [groupId]: !prev[groupId] }));
  };

  const openHostError = useCallback((e: React.MouseEvent, hostName: string, title: string, message: string) => {
    e.stopPropagation();
    setHostErrorModal({ hostName, title, message });
  }, []);

  // 交互菜单开关、搜索或分组切换时，未变化的卡片无需重新计算地址和指标。
  const addressProps = useCallback((item: any) => {
    const address = resolvePreferredHostPublicIP(
      item.host.id, item.public_ipv4, item.public_ipv6, hostIPFamily, item.host.address
    );
    if (!address) return null;
    const masked = address.family === 'v6' ? '••••:••••:••••:••••' : '•••.•••.•••.•••';
    return {
      address: { ...address, masked }, hostId: item.host.id, masked: maskIPs,
      copied: copiedIPHostId === item.host.id, copy: handleCopyHostIP, toggle: toggleHostIPFamily,
    };
  }, [hostIPFamily, maskIPs, copiedIPHostId, handleCopyHostIP, toggleHostIPFamily]);

  const renderHostCard = (item: any) => (
    <HostCard key={item.host.id} item={item} folderName={folderNameMap.get(item.host.folder_id)}
      mobile={isMobile} stale={staleIds.has(item.host.id)} addressProps={addressProps}
      select={onSelectHost} showError={openHostError} />
  );

  return (
    <div className="hm-fleet space-y-4 md:space-y-5">
      <FleetSummary
        fleet={fleet}
        abnormal={abnormalHostsCount}
        onlyAbnormal={statusFilter === 'abnormal'}
        toggleFilter={() => setStatusFilter(prev => prev === 'abnormal' ? 'ALL' : 'abnormal')}
        openAlerts={onGoAlerts}
      />

      {isMobile ? (
        <div className="space-y-2.5">
          <div className="flex items-center gap-2">
            <div className="flex-1 min-w-0">
              <GlassInput
                size="md"
                value={q}
                onValueChange={setQ}
                clearLabel="清空"
                start={<Search />}
                aria-label="按主机、IP、三字码、分组搜索"
                placeholder="搜索节点或 IP"
                className="w-full"
              />
            </div>
            <GlassButton
              size="md"
              material={activeFilterCount > 0 ? 'tinted' : 'clear'}
              onClick={() => setShowFilterSheet(true)}
              aria-label="筛选分组与模式"
              iconPosition="start"
              icon={<SlidersHorizontal />}
              className={`!px-3.5 shrink-0 ${
                activeFilterCount > 0 ? 'hm-primary' : ''
              }`}
            >
              筛选{activeFilterCount > 0 ? `(${activeFilterCount})` : ''}
            </GlassButton>
            <div className="relative shrink-0">
              <GlassButton
                size="md"
                onClick={() => setShowMoreSheet(true)}
                aria-label="更多节点运维操作"
                icon={<MoreHorizontal />}
                className="w-10 !px-0"
              />
              {(showUpgradeEntry || maskIPs) && (
                <span
                  aria-hidden="true"
                  className={`pointer-events-none absolute top-1.5 right-1.5 size-2 rounded-full ring-2 ring-[var(--hm-bg)] ${
                    showUpgradeEntry
                      ? 'bg-hm-positive'
                      : 'bg-hm-caution'
                  }`}
                />
              )}
            </div>
          </div>

          <SegmentedControl
            aria-label="按地区筛选"
            options={regionOptions}
            value={regionFilter}
            onChange={setRegionFilter}
            fill
            scrollable
            className="hm-region-switch"
          />
        </div>
      ) : (
        <div className="hm-fleet-controls">
          <div className="contents">
            <GlassInput
              size="sm"
              value={q}
              onValueChange={setQ}
              clearLabel="清空"
              start={<Search />}
              aria-label="按主机、IP、三字码、分组搜索"
              placeholder="搜索节点或 IP"
              className="w-full hm-fleet-search"
            />
            <SegmentedControl
              value={regionFilter}
              onChange={setRegionFilter}
              aria-label="按地区筛选"
              className="hm-region-switch"
              options={regionOptions}
            />
            <div className="relative inline-flex items-center min-w-[108px] max-w-[160px]">
              <Folder className="w-3.5 h-3.5 text-hm-accent shrink-0 pointer-events-none absolute left-2.5 z-[1]" />
              <SelectDropdown
                value={folderFilter}
                onChange={setFolderFilter}
                className="w-full min-w-[108px]"
                buttonClassName="!pl-7"
                options={[
                  { value: 'ALL', label: `全部分组 (${hosts.length})` },
                  ...folders.map((f) => ({ value: f.id, label: f.name })),
                  { value: 'UNGROUPED', label: '未分组' },
                ]}
              />
            </div>
            <SelectDropdown
              value={profileFilter}
              onChange={setProfileFilter}
              className="min-w-[104px]"
              options={[
                { value: 'monitored', label: '已监控节点' },
                { value: 'ALL', label: '全部模式' },
                { value: 'full', label: '标准模式' },
                { value: 'ops-lite', label: '轻量运维' },
                { value: 'monitor-only', label: '仅监控' },
              ]}
            />
            {statusFilter === 'abnormal' && (
              <GlassButton
                size="sm"
                material="clear"
                tone="warn"
                onClick={() => setStatusFilter('ALL')}
                icon={<X />}
                iconPosition="end"
                className="hm-clear-status"
                title="点击清除异常节点筛选"
              >
                仅离线/异常节点
              </GlassButton>
            )}
          </div>

          <div className="hm-fleet-actions flex flex-wrap items-center gap-2">
            {showUpgradeEntry && (
              <GlassButton
                size="sm"
                material="clear"
                tone="warn"
                onClick={() => setUpgradeOpen(true)}
                iconPosition="start"
                icon={<ArrowUpCircle />}
              >
                {upgradeLabel}
              </GlassButton>
            )}

            {/* 运维工具收纳下拉菜单（点击外部 / ESC 自动关闭） */}
            <div ref={opsMenuRef} className="relative">
              <GlassButton
                size="sm"
                material="clear"
                tone={maskIPs ? 'warn' : 'neutral'}
                onClick={() => setOpsMenuOpen((v) => !v)}
                aria-expanded={opsMenuOpen}
                aria-haspopup="menu"
                iconPosition="start"
                icon={<Wrench />}
              >
                运维工具
              </GlassButton>

              {opsMenuOpen && (
                <div
                  role="menu"
                  className="hm-glass-popover hm-anim-dialog absolute right-0 mt-2 w-56 rounded-[18px] p-1.5 z-30 space-y-0.5 text-xs"
                >
                  <button
                    type="button"
                    role="menuitem"
                    onClick={() => {
                      setOpsMenuOpen(false);
                      setFolderErr('');
                      setShowFolderModal(true);
                    }}
                    className="w-full px-3 py-2 rounded-[10px] text-left text-[var(--hm-text)] hover:bg-[var(--hm-surface-2)] flex items-center justify-between gap-2 transition"
                  >
                    <span className="inline-flex items-center gap-2">
                      <FolderPlus className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                      <span>管理分组</span>
                    </span>
                    <StatusPill tone="neutral" className="font-mono text-[10px] px-2 py-0">
                      {folders.length}
                    </StatusPill>
                  </button>
                  <button
                    type="button"
                    role="menuitem"
                    onClick={() => {
                      setOpsMenuOpen(false);
                      setShowBatchSSH(true);
                    }}
                    className="w-full px-3 py-2 rounded-[10px] text-left text-[var(--hm-text)] hover:bg-[var(--hm-surface-2)] flex items-center justify-between gap-2 transition"
                  >
                    <span className="inline-flex items-center gap-2">
                      <Terminal className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                      <span>批量开启 SSH</span>
                    </span>
                  </button>
                  <div className="my-1 border-t border-[var(--hm-border)]" />
                  <button
                    type="button"
                    role="menuitem"
                    onClick={() => {
                      toggleMaskIPs();
                      setOpsMenuOpen(false);
                    }}
                    className="w-full px-3 py-2 rounded-[10px] text-left text-[var(--hm-text)] hover:bg-[var(--hm-surface-2)] flex items-center justify-between gap-2 transition"
                  >
                    <span className="inline-flex items-center gap-2">
                      {maskIPs ? (
                        <EyeOff className="w-3.5 h-3.5 text-hm-warn shrink-0" />
                      ) : (
                        <Eye className="w-3.5 h-3.5 text-[var(--hm-muted)] shrink-0" />
                      )}
                      <span>脱敏 IP</span>
                    </span>
                    <StatusPill tone={maskIPs ? 'warn' : 'neutral'} className="text-[10px] px-2 py-0">
                      {maskIPs ? '已开启' : '关闭'}
                    </StatusPill>
                  </button>
                </div>
              )}
            </div>

            <SegmentedControl
              value={view}
              aria-label="节点视图"
              onChange={setView}
              options={[
                { value: 'grid', label: '', icon: <LayoutGrid className="w-4 h-4" />, title: '卡片视图', 'aria-label': '卡片视图' },
                { value: 'table', label: '', icon: <TableIcon className="w-4 h-4" />, title: '表格视图', 'aria-label': '表格视图' },
              ]}
            />
          </div>
        </div>
      )}

      {upgrade.job && !upgradeOpen && (
        <UpgradeBanner job={upgrade.job} onOpen={() => setUpgradeOpen(true)} onDismiss={upgrade.dismiss} />
      )}

      {/* 主机视图 */}
      {!fleet ? (
        <NodeCardsSkeleton count={6} label="正在加载主机节点..." />
      ) : filtered.length === 0 ? (
        <div className="hm-card p-12 text-center space-y-3.5">
          <span className="mx-auto flex size-12 items-center justify-center rounded-2xl bg-[var(--hm-surface-2)] text-[var(--hm-muted)]">
            <Cpu className="w-6 h-6" />
          </span>
          <div className="text-sm text-[var(--hm-text-secondary)]">
            {statusFilter === 'abnormal'
              ? abnormalHostsCount === 0 ? '暂无离线或异常节点' : '当前筛选范围内没有离线或异常节点'
              : hosts.length === 0
                ? '尚未接入任何主机节点'
                : '暂无匹配主机节点'}
          </div>
          <div className="flex flex-wrap items-center justify-center gap-2">
            {statusFilter === 'abnormal' && (
              <GlassButton size="sm" onClick={() => setStatusFilter('ALL')}>
                查看全部节点
              </GlassButton>
            )}
            {hosts.length === 0 && (
              <GlassButton
                size="sm"
                material="tinted"
                iconPosition="start"
                icon={<Plus />}
                onClick={onOpenAdd}
                className="hm-primary"
              >
                接入首个节点
              </GlassButton>
            )}
            {hiddenOpsLiteCount > 0 && (
              <GlassButton size="sm" onClick={() => setProfileFilter('ALL')}>
                显示隐藏的 {hiddenOpsLiteCount} 个仅运维节点
              </GlassButton>
            )}
          </div>
        </div>
      ) : isMobile ? (
        /* 移动端（<768px）：强制卡片视图 + 分组折叠吸顶（不覆写 PC view 偏好） */
        <div className="space-y-3">
          {mobileGroupedSections.map((sec) => {
            const collapsed = Boolean(collapsedGroups[sec.id]);
            const onlineCnt = sec.items.filter((x) => x.online).length;
            return (
              <div key={sec.id} className="space-y-2.5">
                {sec.showHeader && (
                  <button
                    type="button"
                    aria-expanded={!collapsed}
                    onClick={() => toggleGroupCollapsed(sec.id)}
                    className="sticky top-[var(--hm-sticky-top)] z-10 w-full py-2 min-h-10 bg-[var(--hm-bg)] flex items-center justify-between gap-2 text-left"
                  >
                    <span className="inline-flex items-center gap-1.5 min-w-0">
                      {collapsed ? (
                        <ChevronRight className="w-4 h-4 text-[var(--hm-muted)] shrink-0" />
                      ) : (
                        <ChevronDown className="w-4 h-4 text-[var(--hm-muted)] shrink-0" />
                      )}
                      <Folder className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                      <span className="text-xs font-semibold text-[var(--hm-text)] truncate">{sec.name}</span>
                    </span>
                    <StatusPill tone={onlineCnt === sec.items.length ? 'ok' : 'neutral'} className="font-mono text-[10px]">
                      {onlineCnt}/{sec.items.length} 在线
                    </StatusPill>
                  </button>
                )}
                {!collapsed && (
                  <div className="hm-host-grid">
                    {sec.items.map(renderHostCard)}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      ) : view === 'grid' ? (
        <div className="hm-host-grid">{filtered.map(renderHostCard)}</div>
      ) : (
        /* PC 端重构表格视图：.hm-table + sticky 表头 + 9 列防折行 + 多列排序 + 右对齐微型进度条 */
        <div className="hm-card overflow-hidden">
          <div className="hm-fleet-table overflow-auto max-h-[max(300px,calc(100dvh-250px))]">
            <table className="hm-table w-full text-left text-xs tabular-nums border-collapse">
              <thead className="sticky top-0 z-10 border-b border-[var(--hm-border)] text-[11px] font-semibold text-[var(--hm-muted)]">
                <tr className="whitespace-nowrap">
                  {([
                    { key: 'name' as TableSortKey, label: '主机 / 分组', align: 'left', px: 'px-4' },
                    { key: null, label: '公网 IP', align: 'left', px: 'px-3' },
                    { key: 'health' as TableSortKey, label: '健康分', align: 'right', px: 'px-3' },
                    { key: 'cpu' as TableSortKey, label: 'CPU', align: 'right', px: 'px-3' },
                    { key: 'mem' as TableSortKey, label: '内存', align: 'right', px: 'px-3' },
                    { key: 'disk' as TableSortKey, label: '磁盘', align: 'right', px: 'px-3' },
                    { key: 'net' as TableSortKey, label: '实时带宽', align: 'right', px: 'px-3' },
                    { key: 'billing' as TableSortKey, label: '周期流量', align: 'right', px: 'px-3' },
                    { key: 'status' as TableSortKey, label: '状态 / 运行', align: 'right', px: 'px-4' },
                  ] as const).map((col) => {
                    const active = col.key !== null && tableSort?.key === col.key;
                    const dir = active ? tableSort?.dir : null;
                    return (
                      <th
                        key={col.label}
                        scope="col"
                        aria-sort={dir ? (dir === 'asc' ? 'ascending' : 'descending') : undefined}
                        className={`py-3 ${col.px} bg-[var(--hm-panel-alt)] ${col.align === 'right' ? 'text-right' : 'text-left'}`}
                      >
                        {col.key ? (
                          <button
                            type="button"
                            onClick={() => toggleTableSort(col.key)}
                            className={`group inline-flex items-center gap-1 font-semibold transition ${
                              col.align === 'right' ? 'justify-end ml-auto' : ''
                            } ${active ? 'text-hm-accent' : 'text-[var(--hm-muted)] hover:text-[var(--hm-text)]'}`}
                            title={`按「${col.label}」排序`}
                          >
                            <span>{col.label}</span>
                            {dir === 'asc' ? (
                              <ArrowUp className="w-3 h-3 text-hm-accent shrink-0" />
                            ) : dir === 'desc' ? (
                              <ArrowDown className="w-3 h-3 text-hm-accent shrink-0" />
                            ) : (
                              <ArrowUpDown className="w-3 h-3 opacity-35 group-hover:opacity-80 shrink-0" />
                            )}
                          </button>
                        ) : (
                          col.label
                        )}
                      </th>
                    );
                  })}
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--hm-border)]">
                {sortedTableHosts.map((item) => {
                  const h = item.host;
                  const lat = item.latest;
                  const bill = item.billing;
                  const isLite = h.profile === 'ops-lite' || !h.modules?.metrics;
                  const stale = staleIds.has(h.id);
                  const binaryUnit = !!h.billing?.use_binary_unit;
                  const ip = addressProps(item);
                  const pubIP = ip?.address;
                  const folderName = folderNameMap.get(h.folder_id);
                  const diskStats = resolveHostDiskStats(lat);
                  const quotaPct = getHostBillingPct(bill);
                  const hasNodeErr = Boolean(h.inbound_error || h.ssh_error);

                  return (
                    <tr
                      key={h.id}
                      onClick={() => onSelectHost(h.id)}
                      className="hm-cv-row cursor-pointer"
                    >
                      {/* 1. 主机名 + 状态点 + SSH + 分组/模式副行 */}
                      <td className={`py-2.5 px-4 whitespace-nowrap ${
                        !item.online
                          ? 'border-l-[3px] border-l-[#8E8E93]/70'
                          : stale
                            ? 'border-l-[3px] border-l-hm-caution/80'
                            : hasNodeErr
                              ? 'border-l-[3px] border-l-hm-negative/80'
                              : 'border-l-[3px] border-l-transparent'
                      }`}>
                        <div className="flex items-center gap-2">
                          <span className={`w-2 h-2 rounded-full shrink-0 ${
                            item.online && !stale
                              ? 'bg-hm-positive'
                              : item.online && stale
                                ? 'bg-hm-caution'
                                : 'bg-[#8E8E93]/65'
                          }`} />
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5">
                              <button type="button" title={h.name} className={`text-left font-semibold max-w-[190px] truncate hover:text-hm-accent ${!item.online ? 'text-[var(--hm-muted)]' : 'text-[var(--hm-text)]'}`}>
                                {h.name}
                              </button>
                              <DirectSSHButton
                                host={h}
                                online={item.online}
                                publicIPv4={item.public_ipv4}
                                publicIPv6={item.public_ipv6}
                                preferredFamily={pubIP ? (pubIP.family === 'v6' ? 'ipv6' : 'ipv4') : undefined}
                                preferredIP={pubIP?.ip}
                                size="xs"
                              />
                              {hasNodeErr && (
                                <button
                                  type="button"
                                  onClick={(e) =>
                                    openHostError(
                                      e,
                                      h.name,
                                      h.inbound_error ? '入站监听异常' : 'SSH 异常',
                                      h.inbound_error || h.ssh_error
                                    )
                                  }
                                  title={h.inbound_error || h.ssh_error}
                                  className="text-hm-error hover:text-hm-error shrink-0"
                                >
                                  <AlertTriangle className="w-3.5 h-3.5" />
                                </button>
                              )}
                            </div>
                            <div className="mt-1 flex items-center gap-1.5 text-[11px] text-[var(--hm-muted)]">
                              {h.iata && <span className="font-mono text-[var(--hm-text-secondary)]">{h.iata}</span>}
                              {folderName && (
                                <span className="inline-flex items-center gap-0.5 truncate max-w-[110px]">
                                  <Folder className="w-2.5 h-2.5 text-hm-accent shrink-0" />
                                  {folderName}
                                </span>
                              )}
                              <span>{h.profile === 'ops-lite' ? '轻量运维' : h.profile === 'monitor-only' ? '仅监控' : '标准'}</span>
                            </div>
                          </div>
                        </div>
                      </td>

                      <td className="py-2.5 px-3 whitespace-nowrap">
                        {ip ? <HostAddress {...ip} /> : '—'}
                      </td>

                      {/* 3. 健康分 */}
                      <td data-num-anim="metric" className="py-2.5 px-3 text-right whitespace-nowrap font-mono font-bold">
                        {!isLite && typeof lat?.health_score === 'number' ? (
                          <span style={{ color: stale ? 'var(--hm-muted)' : healthColor(lat.health_score) }}>
                            {lat.health_score.toFixed(0)}
                          </span>
                        ) : (
                          <span className="text-[var(--hm-muted)] font-normal">—</span>
                        )}
                      </td>

                      <td data-num-anim="metric" className="py-2.5 px-3 text-right">
                        <HostResource label="CPU" table value={isLite ? null : lat?.cpu_used_pct} warning={75} stale={stale} />
                      </td>
                      <td data-num-anim="metric" className="py-2.5 px-3 text-right"
                        title={lat?.mem_total_bytes ? `总内存 ${fmtBytes(lat.mem_total_bytes, true)}` : undefined}>
                        <HostResource label="内存" table value={isLite ? null : lat?.mem_used_pct} stale={stale}
                          caption={!isLite && lat?.mem_total_bytes ? fmtBytes(lat.mem_total_bytes, true) : undefined} />
                      </td>
                      <td data-num-anim="metric" className="py-2.5 px-3 text-right">
                        <HostResource label="磁盘" table value={isLite ? null : diskStats.usedPct} stale={stale} decimals={0}
                          caption={!isLite && diskStats.availBytes !== null ? `余 ${fmtBytes(diskStats.availBytes, true)}` : undefined} />
                      </td>

                      {/* 7. 实时带宽 */}
                      <td data-num-anim="metric" className="py-2.5 px-3 text-right whitespace-nowrap font-mono text-[11px]">
                        {!isLite && lat ? (
                          <div className="leading-tight">
                            <div className="text-[var(--hm-text)]"><span className="text-hm-ok">↑</span> {fmtBps(lat.net_tx_bps)}</div>
                            <div className="text-[var(--hm-muted)]"><span className="text-hm-violet">↓</span> {fmtBps(lat.net_rx_bps)}</div>
                          </div>
                        ) : (
                          <span className="text-[var(--hm-muted)]">—</span>
                        )}
                      </td>

                      {/* 8. 周期流量 + 配额细进度条 */}
                      <td data-num-anim="metric" className="py-2.5 px-3 text-right whitespace-nowrap">
                        {bill ? (
                          <div className="inline-flex flex-col items-end gap-1 min-w-[96px]">
                            <div className="font-mono text-[11px]">
                              <span className="text-[var(--hm-text)]">{fmtBytes(bill.billed_bytes, binaryUnit)}</span>
                              {quotaPct !== null && (
                                <span className={`ml-1 text-[10px] ${
                                  quotaPct >= 95
                                    ? 'text-hm-error font-semibold'
                                    : quotaPct >= 80
                                      ? 'text-hm-warn'
                                      : 'text-hm-accent'
                                }`}>
                                  {quotaPct >= 100 ? quotaPct.toFixed(0) : quotaPct.toFixed(1)}%
                                </span>
                              )}
                            </div>
                            {quotaPct !== null ? (
                              <UsageBar percent={quotaPct} critical={95} className="w-20 !flex-none" />
                            ) : (
                              <span className="text-[10px] font-mono text-[var(--hm-muted)]">95th {bill.billed_p95_mbps.toFixed(1)}M</span>
                            )}
                          </div>
                        ) : (
                          <span className="text-[var(--hm-muted)]">—</span>
                        )}
                      </td>

                      {/* 9. 状态 / 运行时长 & TCP 连接 */}
                      <td className="py-2.5 px-4 text-right whitespace-nowrap">
                        {stale ? (
                          <div className="inline-flex flex-col items-end gap-0.5">
                            <StatusPill tone={!item.online ? 'neutral' : 'warn'} className="text-[10px] px-2 py-0">
                              {!item.online ? '离线' : '数据陈旧'}
                            </StatusPill>
                            <span className="text-[10px] font-mono text-[var(--hm-muted)]">
                              {fmtRelativeTime(lat?.ts_ms || h.last_heartbeat_at)}
                            </span>
                          </div>
                        ) : (
                          <div className="leading-tight font-mono">
                            <div className="text-[11px] text-[var(--hm-text)]">{fmtUptime(lat?.uptime_sec)}</div>
                            <div className="text-[10px] text-[var(--hm-muted)]">
                              {lat && lat.tcp_estab >= 0 ? `TCP ${lat.tcp_estab}` : isLite ? '仅运维' : '在线'}
                            </div>
                          </div>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* 默认隐藏仅运维模式节点时的轻量展开入口 */}
      {filtered.length > 0 && hiddenOpsLiteCount > 0 && (
        <div className="flex justify-center">
          <button
            type="button"
            onClick={() => setProfileFilter('ALL')}
            className="hm-pill-btn text-xs px-4 py-1.5 mobile:w-full mobile:min-h-[42px]"
          >
            <Terminal className="w-3.5 h-3.5 text-hm-violet shrink-0" />
            <span className="truncate">已默认隐藏 {hiddenOpsLiteCount} 个仅运维模式节点 · 点击展示</span>
          </button>
        </div>
      )}

      {/* 移动端筛选 Sheet（分组 / 模式 / 管理分组入口） */}
      <Sheet
        open={showFilterSheet}
        onClose={() => setShowFilterSheet(false)}
        variant="auto"
        desktop="none"
        title="筛选节点"
        footer={
          <div className="grid grid-cols-2 gap-2">
            <GlassButton
              size="md"
              onClick={() => {
                setFolderFilter('ALL');
                setProfileFilter('monitored');
              }}
              className="w-full"
            >
              重置默认
            </GlassButton>
            <GlassButton
              size="md"
              material="tinted"
              onClick={() => setShowFilterSheet(false)}
              className="w-full hm-primary"
            >
              完成 ({filtered.length})
            </GlassButton>
          </div>
        }
      >
        <div className="space-y-4 text-xs">
          {/* 分组选择 */}
          <div className="space-y-2">
            <div className="flex items-center justify-between gap-2">
              <span className="font-semibold text-[var(--hm-text)]">所属分组</span>
              <button
                type="button"
                onClick={() => {
                  setShowFilterSheet(false);
                  setFolderErr('');
                  setShowFolderModal(true);
                }}
                className="hm-pill-btn h-8 px-2.5 text-[11px] !text-hm-accent"
              >
                <FolderPlus className="w-3.5 h-3.5 shrink-0" />
                <span>管理分组</span>
              </button>
            </div>
            <div className="flex flex-wrap gap-2">
              {[
                { value: 'ALL', label: `全部分组 (${hosts.length})` },
                ...folders.map((f) => ({
                  value: f.id,
                  label: `${f.name} (${hosts.filter((x) => x.host.folder_id === f.id).length})`,
                })),
                { value: 'UNGROUPED', label: '未分组' },
              ].map((opt) => {
                const active = folderFilter === opt.value;
                return (
                  <button
                    key={opt.value}
                    type="button"
                    onClick={() => setFolderFilter(opt.value)}
                    className={`hm-pill-btn min-h-[36px] px-3.5 text-xs ${
                      active ? 'hm-pill-btn-active' : ''
                    }`}
                  >
                    {opt.label}
                  </button>
                );
              })}
            </div>
          </div>

          {/* 节点模式选择 */}
          <div className="space-y-2">
            <div className="font-semibold text-[var(--hm-text)]">节点模式</div>
            <div className="grid grid-cols-2 gap-2">
              {[
                { value: 'monitored', label: '已监控节点' },
                { value: 'ALL', label: '全部模式' },
                { value: 'full', label: '标准模式' },
                { value: 'ops-lite', label: '轻量运维' },
                { value: 'monitor-only', label: '仅监控' },
              ].map((opt) => {
                const active = profileFilter === opt.value;
                return (
                  <button
                    key={opt.value}
                    type="button"
                    onClick={() => setProfileFilter(opt.value)}
                    className={`min-h-[42px] px-3.5 rounded-[12px] border text-xs font-medium text-left flex items-center justify-between gap-2 transition ${
                      active
                        ? 'bg-hm-accent/14 border-hm-accent/42 text-hm-accent font-semibold'
                        : 'hm-card-subtle text-[var(--hm-text)] hover:border-[var(--hm-border-strong)]'
                    }`}
                  >
                    <span>{opt.label}</span>
                    {active && <Check className="w-3.5 h-3.5 shrink-0" />}
                  </button>
                );
              })}
            </div>
          </div>
        </div>
      </Sheet>

      {/* 移动端更多操作 ⋯ Sheet（升级全部节点 / 批量开启 SSH / 脱敏 IP） */}
      <Sheet
        open={showMoreSheet}
        onClose={() => setShowMoreSheet(false)}
        variant="auto"
        desktop="none"
        title="更多节点操作"
      >
        <div className="space-y-2 text-sm">
          {showUpgradeEntry && (
            <button
              type="button"
              onClick={() => {
                setShowMoreSheet(false);
                setUpgradeOpen(true);
              }}
              className="w-full min-h-[48px] px-3.5 rounded-[14px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn font-medium flex items-center justify-between gap-3 text-left disabled:opacity-45"
            >
              <span className="inline-flex items-center gap-2.5 min-w-0">
                <ArrowUpCircle className="w-4 h-4 shrink-0" />
                <span className="truncate">
                  {upgradeLabel}
                </span>
              </span>
              <ChevronRight className="w-4 h-4 shrink-0 opacity-70" />
            </button>
          )}

          <button
            type="button"
            onClick={() => {
              setShowMoreSheet(false);
              setShowBatchSSH(true);
            }}
            className="w-full min-h-[48px] px-3.5 rounded-[14px] hm-card-subtle text-[var(--hm-text)] font-medium flex items-center justify-between gap-3 text-left active:bg-[var(--hm-surface-3)]"
          >
            <span className="inline-flex items-center gap-2.5 min-w-0">
              <Terminal className="w-4 h-4 text-hm-accent shrink-0" />
              <span>批量开启 SSH</span>
            </span>
            <ChevronRight className="w-4 h-4 shrink-0 text-[var(--hm-muted)]" />
          </button>

          <button
            type="button"
            onClick={() => {
              toggleMaskIPs();
              setShowMoreSheet(false);
            }}
            className={`w-full min-h-[48px] px-3.5 rounded-[14px] border font-medium flex items-center justify-between gap-3 text-left ${
              maskIPs
                ? 'bg-hm-caution/12 border-hm-caution/30 text-hm-warn'
                : 'hm-card-subtle text-[var(--hm-text)] active:bg-[var(--hm-surface-3)]'
            }`}
          >
            <span className="inline-flex items-center gap-2.5 min-w-0">
              {maskIPs ? <EyeOff className="w-4 h-4 shrink-0" /> : <Eye className="w-4 h-4 text-[var(--hm-muted)] shrink-0" />}
              <span>脱敏隐藏公网 IP</span>
            </span>
            <StatusPill tone={maskIPs ? 'warn' : 'neutral'}>
              {maskIPs ? '已开启' : '未开启'}
            </StatusPill>
          </button>

          <button
            type="button"
            onClick={() => {
              setShowMoreSheet(false);
              setFolderErr('');
              setShowFolderModal(true);
            }}
            className="w-full min-h-[48px] px-3.5 rounded-[14px] hm-card-subtle text-[var(--hm-text)] font-medium flex items-center justify-between gap-3 text-left active:bg-[var(--hm-surface-3)]"
          >
            <span className="inline-flex items-center gap-2.5 min-w-0">
              <FolderPlus className="w-4 h-4 text-hm-accent shrink-0" />
              <span>管理主机分组</span>
            </span>
            <ChevronRight className="w-4 h-4 shrink-0 text-[var(--hm-muted)]" />
          </button>
        </div>
      </Sheet>

      {/* 节点入站 / SSH 错误详情 Sheet（替代纯 title 悬停） */}
      <Sheet
        open={Boolean(hostErrorModal)}
        onClose={() => setHostErrorModal(null)}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-md"
        title={
          hostErrorModal ? (
            <span className="inline-flex items-center gap-2 text-hm-error">
              <AlertTriangle className="w-4 h-4 shrink-0" />
              <span>{hostErrorModal.title}</span>
            </span>
          ) : undefined
        }
        subtitle={hostErrorModal?.hostName}
        footer={
          <div className="flex justify-end">
            <GlassButton
              size="sm"
              material="tinted"
              onClick={() => setHostErrorModal(null)}
              className="w-full sm:w-auto hm-primary"
            >
              知道了
            </GlassButton>
          </div>
        }
      >
        {hostErrorModal && (
          <div className="p-3.5 rounded-[14px] bg-hm-negative/10 border border-hm-negative/28 text-hm-error font-mono text-xs break-words whitespace-pre-wrap select-all">
            {hostErrorModal.message}
          </div>
        )}
      </Sheet>

      {/* 主机分组管理弹窗（迁移至 Sheet） */}
      <Sheet
        open={showFolderModal}
        onClose={() => !folderBusy && setShowFolderModal(false)}
        dismissible={!folderBusy}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-md"
        title={
          <span className="inline-flex items-center gap-2">
            <span className="flex size-7 items-center justify-center rounded-[9px] bg-hm-accent/12 text-hm-accent shrink-0">
              <Folder className="w-4 h-4" />
            </span>
            <span>主机分组管理</span>
          </span>
        }
      >
        <div className="space-y-4">
          {folderErr && (
            <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs">{folderErr}</div>
          )}

          <form onSubmit={createFolder} className="flex items-center gap-2">
            <input
              required
              value={newFolderName}
              onChange={(e) => setNewFolderName(e.target.value)}
              placeholder="输入新分组名，如 Home / 海外 VPS"
              className="hm-input flex-1 min-w-0 h-10 px-3 text-xs"
            />
            <GlassButton
              type="submit"
              size="md"
              material="tinted"
              disabled={folderBusy}
              className="hm-primary shrink-0"
            >
              新建
            </GlassButton>
          </form>

          <div className="space-y-2 md:max-h-64 md:overflow-y-auto text-xs">
            {folders.length === 0 ? (
              <div className="py-6 text-center text-[var(--hm-muted)] hm-card-subtle">暂无主机分组</div>
            ) : (
              folders.map((f) => {
                const count = hosts.filter((x) => x.host.folder_id === f.id).length;
                return (
                  <div key={f.id} className="hm-card-subtle px-3.5 py-2 mobile:min-h-[48px] flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <Folder className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                      <span className="font-medium text-[var(--hm-text)] truncate">{f.name}</span>
                      <StatusPill tone="neutral" className="text-[10px] px-2 py-0">{count} 台</StatusPill>
                    </div>
                    <button
                      type="button"
                      onClick={() => deleteFolder(f)}
                      aria-label={`删除分组 ${f.name}`}
                      className="hm-pill-btn size-8 !p-0 hover:!text-hm-error hover:!border-hm-negative/35 hover:!bg-hm-negative/12 shrink-0"
                      title="删除分组"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                );
              })
            )}
          </div>
        </div>
      </Sheet>

      {upgradeOpen && (
        <Suspense fallback={null}>
          <FleetUpgradeDialog
            job={upgrade.job}
            count={targets.size}
            version={serverVer}
            onStart={() => upgrade.start(targets, serverVer, targetModules)}
            onClose={() => {
              setUpgradeOpen(false);
              upgrade.dismiss();
            }}
          />
        </Suspense>
      )}

      {/* 删除主机分组确认弹窗 */}
      <ConfirmGlassDialog
        open={Boolean(confirmDeleteFolder)}
        onOpenChange={(open) => {
          if (!open) setConfirmDeleteFolder(null);
        }}
        icon={<Trash2 className="text-hm-error" />}
        title="确认删除分组"
        description={
          confirmDeleteFolder
            ? `确定删除分组「${confirmDeleteFolder.name}」？组内主机将自动移至「未分组」，不会删除主机本身。`
            : undefined
        }
        confirmVariant="solid"
        confirmLabel="删除分组"
        cancelLabel="取消"
        onConfirm={() => {
          if (confirmDeleteFolder) return executeDeleteFolder(confirmDeleteFolder);
          return undefined;
        }}
      />

      {/* 批量开启直连 SSH 弹窗 */}
      {showBatchSSH && (
        <Suspense fallback={
          <Sheet open onClose={() => setShowBatchSSH(false)} title="批量开启 SSH"
            variant="full" desktopMaxWidth="max-w-2xl" closeLabel="取消">
            <LoadingPill label="正在加载节点列表…" />
          </Sheet>
        }>
          <DirectSSHBatchEnableModal
            fleetHosts={hosts}
            onClose={() => setShowBatchSSH(false)}
            onCompleted={() => onRefresh()}
            onSelectHost={onSelectHost}
          />
        </Suspense>
      )}
    </div>
  );
};
