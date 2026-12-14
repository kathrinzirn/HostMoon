import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Moon, Sun, ArrowLeft, AlertTriangle, RefreshCw, Server } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { apiFetch } from '../api';
import { SegmentedControl } from '../components/SegmentedControl';
import { BrandLogo } from '../components/ui/BrandLogo';
import { PublicPortalSkeleton } from '../components/ui/LoadingState';
import { useIsMobile } from '../hooks/useMediaQuery';
import { useVisibilityRefresh } from '../hooks/useVisibilityRefresh';
import { PublicHostList, publicHostRow } from './PublicHostList';
// hm:if network
import { usePublicNetwork } from './PublicNetwork';
// hm:end
import './portal.css';

interface PublicPortalProps {
  previewMode?: boolean;
  onExitPreview?: () => void;
  lightTheme: boolean;
  onToggleTheme: () => void;
  onApplyDefaultTheme?: (isLight: boolean) => void;
}

const PORTAL_CONTAINER =
  'hm-page-frame w-full min-w-0';

type PublicTab =
  // hm:if network
  | 'china'
  // hm:end
  | 'global';

export interface OverviewInput {
  data: any;
  hosts: any[];
  tab: PublicTab;
  setTab: (tab: PublicTab) => void;
  lightTheme: boolean;
  isMobile: boolean;
  aliveRef: React.RefObject<boolean>;
  nodeStatus: string;
}

export interface PublicOverview {
  tabs: { value: PublicTab; label: string; icon?: React.ReactNode }[];
  stats: string;
  layout?: string;
  failedView?: string;
  hasSnapshot?: boolean;
  retry?: () => Promise<void>;
  content: React.ReactNode;
}

function usePublicNodes({ data, hosts, tab, isMobile, nodeStatus }: OverviewInput): PublicOverview {
  const rows = useMemo(() => hosts.filter(h => h.public_id).map(publicHostRow), [hosts]);
  const visible = data?.config?.show_nodes_tab !== false && rows.length > 0;
  return {
    tabs: visible ? [{ value: 'global', label: '节点状态', icon: isMobile ? undefined : <Server /> }] : [],
    stats: nodeStatus,
    content: visible && tab === 'global' ? <PublicHostList rows={rows} /> : null,
  };
}

// 整个构建只有一个概览实现。页面切换时保留所选节点和图表状态。
const usePublicOverview = [
  // hm:if network
  usePublicNetwork,
  // hm:end
  usePublicNodes,
][0];

export const PublicPortal: React.FC<PublicPortalProps> = ({
  previewMode, onExitPreview, lightTheme, onToggleTheme, onApplyDefaultTheme
}) => {
  const isMobile = useIsMobile();
  const [data, setData] = useState<any>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [tab, setTab] = useState<PublicTab>('global');
  const aliveRef = useRef(true);
  const summaryInFlightRef = useRef(false);
  const appliedDefaultThemeRef = useRef(false);

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const loadSummary = useCallback(async (usePrefetch = false) => {
    if (!usePrefetch && summaryInFlightRef.current) return;
    summaryInFlightRef.current = true;
    try {
      if (usePrefetch && typeof window !== 'undefined' && window.__HOSTMOON_SUMMARY_PROMISE__) {
        const pre = window.__HOSTMOON_SUMMARY_PROMISE__;
        window.__HOSTMOON_SUMMARY_PROMISE__ = null;
        const preData = await pre;
        if (!aliveRef.current) return;
        if (preData && preData.config) {
          setData(preData);
          setLoadFailed(false);
          return;
        }
      }
      const res = await apiFetch<any>('/api/public/summary', { skipAuthRedirect: true });
      if (!aliveRef.current) return;
      setData(res);
      setLoadFailed(false);
    } catch (ex: any) {
      if (!aliveRef.current) return;
      if (ex?.status === 404) {
        try {
          const fallback = await apiFetch<any>('/api/public/overview', { skipAuthRedirect: true });
          if (!aliveRef.current) return;
          setData(fallback);
          setLoadFailed(false);
          return;
        } catch {
          // fall through
        }
      }
      if (aliveRef.current) setLoadFailed(true);
    } finally {
      summaryInFlightRef.current = false;
    }
  }, []);

  useEffect(() => {
    void loadSummary(true);
    const timer = setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      void loadSummary(false);
    }, 15000);
    return () => {
      clearInterval(timer);
    };
  }, [loadSummary]);

  useVisibilityRefresh(() => {
    void loadSummary(false);
  }, 12000);

  const cfg = data?.config || {};
  const hosts: any[] = data?.hosts || [];

  useEffect(() => {
    if (!appliedDefaultThemeRef.current && cfg.default_theme && onApplyDefaultTheme) {
      appliedDefaultThemeRef.current = true;
      onApplyDefaultTheme(cfg.default_theme === 'light');
    }
  }, [cfg.default_theme, onApplyDefaultTheme]);

  const onlineNodes = hosts.filter(h => h.online && !h.stale).length;
  const overview = usePublicOverview({
    data, hosts, tab, setTab, isMobile, lightTheme, aliveRef,
    nodeStatus: `${onlineNodes}/${hosts.length} 节点在线`,
  });
  const tabOptions = [...overview.tabs];
  let { stats, layout, failedView, hasSnapshot, retry } = overview;
  if (loadFailed) {
    failedView = '状态摘要';
    hasSnapshot = !!data;
    retry = loadSummary;
  }
  const enabledTabs = tabOptions.map(option => option.value);
  const selected = enabledTabs.includes(tab);
  const firstTab = enabledTabs[0];
  useEffect(() => {
    if (firstTab && !selected) setTab(firstTab);
  }, [firstTab, selected]);

  const heroSummary = useMemo(() => {
    const totalNodes = hosts.length;
    const offlineNodes = hosts.filter((h) => !h.online).length;
    const staleNodes = hosts.filter((h) => h.online && h.stale).length;
    let error = offlineNodes >= Math.max(1, Math.ceil(totalNodes / 2));
    let warn = offlineNodes > 0 || staleNodes > 0 || !!failedView;
    return { tone: error ? 'error' : warn ? 'warn' : 'ok' };
  }, [
    hosts, failedView,
  ]);

  return (
    <div className="hm-portal min-h-dvh flex flex-col" data-tabs={tabOptions.length > 1 || undefined}>
      <header className="hm-portal-header">
        <div className={`${PORTAL_CONTAINER} hm-portal-line`}>
          <div className="hm-portal-brand">
            <BrandLogo className="size-8 md:size-9" />
            <div className="min-w-0">
              <h1 className="truncate" title={cfg.site_title}>{cfg.site_title || 'HostMoon Status'}</h1>
              {cfg.subtitle?.trim() && (
                <p className="hidden md:block text-xs hm-portal-muted truncate mt-0.5">{cfg.subtitle}</p>
              )}
            </div>
            {data && (
              <span className="hm-portal-live" data-status={heroSummary.tone}>
                {failedView ? hasSnapshot ? '缓存' : '未更新' : 'LIVE'}
              </span>
            )}
          </div>
          {tabOptions.length > 1 && (
            <SegmentedControl size="md" className="hm-portal-nav" aria-label="公开状态分区"
              value={tab} onChange={setTab} options={tabOptions} />
          )}

          <div className="hm-portal-actions">
            {enabledTabs.includes(tab) && (
              <span data-num-anim="metric" className="hm-portal-stats hidden lg:block tabular-nums">
                {stats}
              </span>
            )}
            {previewMode && onExitPreview && (
              <GlassButton
                size="md"
                material="clear"
                icon={<ArrowLeft />}
                iconPosition="start"
                onClick={onExitPreview}
                aria-label="返回管理后台" title="返回管理后台"
                className="max-lg:w-10 max-lg:!px-0"
              >
                <span className="hidden lg:inline">返回管理后台</span>
              </GlassButton>
            )}
            <GlassButton
              size="md"
              onClick={onToggleTheme}
              aria-label={lightTheme ? '切换深色主题' : '切换浅色主题'}
              title={lightTheme ? '切换深色主题' : '切换浅色主题'}
              className="w-10 !px-0"
            >
              {lightTheme ? <Moon /> : <Sun />}
            </GlassButton>
          </div>
        </div>
      </header>

      <main className={`${PORTAL_CONTAINER} hm-page-main flex-1 space-y-2.5 pb-3 ${layout || ''}`}>
        {cfg.announcement && (
          <div className="hm-portal-announcement px-4 py-3 rounded-[18px] bg-hm-accent/10 border border-hm-accent/24 text-hm-accent dark:text-[#98CEFF] text-xs leading-relaxed break-words">
            {cfg.announcement}
          </div>
        )}

        {failedView && (
          <div role="status" className="px-4 py-2.5 rounded-xl bg-hm-caution/10 border border-hm-caution/30 text-hm-warn text-xs flex items-center gap-2">
            <AlertTriangle className="size-4 shrink-0" />
            <span className="flex-1">{failedView}更新失败。{hasSnapshot ? '当前显示上次数据。' : ''}页面每 15 秒自动重试。</span>
            <GlassButton size="sm" icon={<RefreshCw />} iconPosition="start" onClick={() => retry?.()}>
              重试
            </GlassButton>
          </div>
        )}

        {!data && !loadFailed && <PublicPortalSkeleton />}

        {data && enabledTabs.length === 0 && (
          <div className="hm-card p-12 text-center text-xs text-[var(--hm-muted)]">暂无公开展示的状态板块</div>
        )}

        {overview.content}

      </main>

      <footer className="mt-5 md:mt-6 border-t border-[var(--hm-border)] py-5 pb-[calc(var(--hm-safe-b)+20px)] text-[11.5px] text-[var(--hm-muted)]">
        <div className={`${PORTAL_CONTAINER} flex flex-wrap items-center justify-center gap-x-3 gap-y-1.5`}>
          <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
            Powered By{' '}
            <span className="inline-flex items-center gap-1 font-semibold tracking-tight text-[var(--hm-text)]">
              <BrandLogo className="size-4" /> HostMoon
            </span>
          </span>{' '}
        </div>
      </footer>
    </div>
  );
};
