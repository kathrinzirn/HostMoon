import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  Route,
  RefreshCw,
  Clock,
  ArrowRight,
  History,
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  Check,
  MapPin,
  Pencil,
  RotateCcw,
  X,
} from 'lucide-react';
import { apiFetch, fmtMs, fmtTime } from '../api';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { StatusPill, copyWithToast } from './ui/GlassSurface';
import { hasMeaningfulRouteChange, hopAsnTextClass, hopTagClass, routeBadgeClass } from '../utils/networkColors';
import {
  formatTraceGroupTimeRange,
  groupConsecutiveTraceHistory,
  isStabilizedTraceRecord,
} from '../utils/traceHistory';
import { Sheet } from './ui/Sheet';
import { SegmentedControl } from './SegmentedControl';
import { useIsMobile, useIsShortLandscape, useMediaQuery } from '../hooks/useMediaQuery';
import type { ChinaReturnWaypoint } from './ChinaReturnGlobe';

export interface TraceHopItem {
  ttl: number;
  ip?: string;
  hostname?: string;
  asn?: string;
  org?: string;
  isp?: string;
  location?: string;
  geo_overridden?: boolean;
  geo_override_iata?: string;
  orig_location?: string;
  rtt_ms: number;
  min_rtt_ms: number;
  max_rtt_ms: number;
  loss_pct: number;
  timeout: boolean;
  tag?: string;
}

export interface NetTraceRecordItem {
  id: number;
  source_host_id: string;
  source_host_name?: string;
  target_id?: string;
  target_name: string;
  target_addr: string;
  resolved_ip?: string;
  iata: string;
  isp: string;
  family: string;
  protocol: string;
  route_label: string;
  route_path?: string;
  route_detail: string;
  route_tier: 'premium' | 'direct' | 'transit' | 'normal' | string;
  asn_path: string[];
  route_signature: string;
  changed_from?: string;
  hop_count: number;
  final_rtt_ms: number;
  success: boolean;
  error?: string;
  hops?: TraceHopItem[];
  waypoints?: ChinaReturnWaypoint[];
  collected_at: string;
}

function hopRttBarColor(ms: number): string {
  if (ms <= 40) return '#30D158';
  if (ms <= 100) return '#0A84FF';
  if (ms <= 180) return '#FF9F0A';
  return '#FF453A';
}

export interface TraceRouteDrawerTarget {
  sourceHostId: string;
  sourceHostName: string;
  iata: string;
  cityLabel: string;
  isp: string;
  family: 'ipv4' | 'ipv6';
  latest?: NetTraceRecordItem | null;
}

interface IATACatalogItem {
  code: string;
  label: string;
  lat: number;
  lon: number;
}

let cachedIATACatalog: IATACatalogItem[] | null = null;
const IATA_DATALIST_ID = 'hm-trace-iata-catalog';

interface TraceRouteDrawerProps {
  target: TraceRouteDrawerTarget | null;
  onClose: () => void;
  onTraceUpdated?: (rec: NetTraceRecordItem) => void;
  /** 当人工标定更正被保存或恢复默认时触发，用于刷新页面四网矩阵与 3D 地球 */
  onOverridesChanged?: () => void;
}

export const TraceRouteDrawer: React.FC<TraceRouteDrawerProps> = ({
  target,
  onClose,
  onTraceUpdated,
  onOverridesChanged,
}) => {
  const isMobile = useIsMobile();
  const isShortLandscape = useIsShortLandscape();
  const isLgDesktop = useMediaQuery('(min-width: 1024px)');
  const isCompactLayout = isMobile || isShortLandscape || !isLgDesktop;

  const [history, setHistory] = useState<NetTraceRecordItem[]>([]);
  const [selectedId, setSelectedId] = useState<number | null>(null);
  const [expandedGroups, setExpandedGroups] = useState<Record<string, boolean>>({});
  const [loading, setLoading] = useState(false);
  const [running, setRunning] = useState(false);
  const [err, setErr] = useState('');
  const [activeTab, setActiveTab] = useState<'current' | 'history'>('current');
  const [copiedIpKey, setCopiedIpKey] = useState<string>('');
  const [iataCatalog, setIataCatalog] = useState<IATACatalogItem[]>(() => cachedIATACatalog || []);
  const [editingKey, setEditingKey] = useState<string>('');
  const [editIp, setEditIp] = useState<string>('');
  const [editIata, setEditIata] = useState<string>('');
  const [editLocation, setEditLocation] = useState<string>('');
  const [editAutoLocation, setEditAutoLocation] = useState<string>('');
  const [editOrigLocation, setEditOrigLocation] = useState<string>('');
  const [editWasOverridden, setEditWasOverridden] = useState<boolean>(false);
  const [editLat, setEditLat] = useState<string>('');
  const [editLon, setEditLon] = useState<string>('');
  const [savingOverride, setSavingOverride] = useState<boolean>(false);
  const [overrideErr, setOverrideErr] = useState<string>('');

  const loadHistory = useCallback(async (t: TraceRouteDrawerTarget, preferId?: number): Promise<NetTraceRecordItem[]> => {
    setLoading(true);
    setErr('');
    try {
      const qs = new URLSearchParams({
        source_host_id: t.sourceHostId,
        iata: t.iata,
        isp: t.isp,
        family: t.family,
        limit: '50',
      });
      const res = await apiFetch<{ items: NetTraceRecordItem[] }>(`/api/v1/network/traces/history?${qs}`);
      const list = res?.items || [];
      setHistory(list);
      if (preferId && list.some((x) => x.id === preferId)) {
        setSelectedId(preferId);
      } else if (list.length > 0) {
        setSelectedId(list[0].id);
      } else {
        setSelectedId(null);
      }
      return list;
    } catch (e: any) {
      setErr(e.message || '加载历史记录失败');
      return [];
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    if (!target) return;
    setActiveTab('current');
    setExpandedGroups({});
    setCopiedIpKey('');
    setEditingKey('');
    setOverrideErr('');
    void loadHistory(target);
  }, [target, loadHistory]);

  useEffect(() => {
    if (!target || cachedIATACatalog) return;
    let cancelled = false;
    apiFetch<{ iata_catalog?: IATACatalogItem[] }>('/api/v1/network/geo-overrides')
      .then((res) => {
        if (cancelled) return;
        const catalog = Array.isArray(res?.iata_catalog) ? res.iata_catalog : [];
        if (catalog.length > 0) {
          cachedIATACatalog = catalog;
          setIataCatalog(catalog);
        }
      })
      .catch(() => {
        // 目录拉取失败不阻塞抽屉查看，保存时后端仍会直接校验 IATA
      });
    return () => {
      cancelled = true;
    };
  }, [target]);

  const iataLookup = useMemo(() => {
    const map = new Map<string, IATACatalogItem>();
    for (const item of iataCatalog) {
      map.set(item.code.toUpperCase(), item);
    }
    return map;
  }, [iataCatalog]);

  const normalizedEditIata = editIata.trim().toUpperCase();
  const matchedCatalogItem = normalizedEditIata ? iataLookup.get(normalizedEditIata) || null : null;
  const needCustomCoords =
    normalizedEditIata.length >= 2 && iataCatalog.length > 0 && !matchedCatalogItem;

  const closeGeoEditor = useCallback(() => {
    setEditingKey('');
    setOverrideErr('');
  }, []);

  const openGeoEditor = useCallback(
    (key: string, hop: TraceHopItem) => {
      if (!hop.ip) return;
      if (editingKey === key) {
        setEditingKey('');
        setOverrideErr('');
        return;
      }
      setEditingKey(key);
      setEditIp(hop.ip);
      setEditIata((hop.geo_override_iata || '').toUpperCase());
      setEditLocation(hop.location || '');
      setEditAutoLocation('');
      setEditOrigLocation(hop.geo_overridden ? hop.orig_location || '' : hop.location || '');
      setEditWasOverridden(Boolean(hop.geo_overridden));
      setEditLat('');
      setEditLon('');
      setOverrideErr('');
    },
    [editingKey]
  );

  const handleEditIataChange = useCallback(
    (raw: string) => {
      const cleaned = raw.replace(/[^a-zA-Z]/g, '').toUpperCase().slice(0, 6);
      setEditIata(cleaned);
      setOverrideErr('');
      const hit = cleaned ? iataLookup.get(cleaned) : undefined;
      if (hit && (!editLocation.trim() || editLocation === editAutoLocation)) {
        setEditLocation(hit.label);
        setEditAutoLocation(hit.label);
      }
    },
    [iataLookup, editLocation, editAutoLocation]
  );

  const activeRec: NetTraceRecordItem | null = useMemo(() => {
    if (history.length > 0) {
      return history.find((x) => x.id === selectedId) || history[0];
    }
    return target?.latest || null;
  }, [history, selectedId, target]);

  const runNow = async () => {
    if (!target || running) return;
    setRunning(true);
    setErr('');
    try {
      const res = await apiFetch<{ record: NetTraceRecordItem }>('/api/v1/network/traces/run', {
        method: 'POST',
        body: JSON.stringify({
          source_host_id: target.sourceHostId,
          iata: target.iata,
          isp: target.isp,
          family: target.family,
        }),
      });
      if (res?.record) {
        onTraceUpdated?.(res.record);
        await loadHistory(target, res.record.id);
      } else {
        await loadHistory(target);
      }
      setActiveTab('current');
    } catch (e: any) {
      setErr(e.message || '执行路由追踪失败');
    } finally {
      setRunning(false);
    }
  };

  const handleCopyIp = useCallback(async (ip: string, key: string) => {
    if (!ip) return;
    const ok = await copyWithToast(ip, `已复制 IP: ${ip}`);
    if (ok) {
      setCopiedIpKey(key);
      window.setTimeout(() => {
        setCopiedIpKey((prev) => (prev === key ? '' : prev));
      }, 1500);
    }
  }, []);

  const hops = activeRec?.hops || [];

  const overriddenHopCount = useMemo(
    () => hops.filter((h) => !h.timeout && h.geo_overridden).length,
    [hops]
  );

  const refreshAfterOverride = useCallback(async () => {
    if (!target) return;
    const prevId = activeRec?.id;
    const list = await loadHistory(target, prevId);
    if (list.length > 0) {
      onTraceUpdated?.(list[0]);
    }
    onOverridesChanged?.();
  }, [target, activeRec?.id, loadHistory, onTraceUpdated, onOverridesChanged]);

  const handleSaveOverride = useCallback(
    async (e: React.FormEvent) => {
      e.preventDefault();
      if (!editIp || savingOverride) return;
      const code = editIata.trim().toUpperCase();
      if (code.length < 2 || code.length > 6 || !/^[A-Z]+$/.test(code)) {
        setOverrideErr('请输入 2~6 位英文 IATA 机场代码（如 PEK / SHA / HKG）');
        return;
      }
      const payload: {
        ip: string;
        iata: string;
        location_text: string;
        lat?: number;
        lon?: number;
      } = {
        ip: editIp,
        iata: code,
        location_text: editLocation.trim(),
      };
      if (needCustomCoords) {
        const latNum = Number(editLat);
        const lonNum = Number(editLon);
        if (
          !editLat.trim() ||
          !editLon.trim() ||
          !Number.isFinite(latNum) ||
          !Number.isFinite(lonNum) ||
          latNum < -90 ||
          latNum > 90 ||
          lonNum < -180 ||
          lonNum > 180
        ) {
          setOverrideErr(`内置坐标库未收录「${code}」，请从候选中选择或填写有效经纬度`);
          return;
        }
        payload.lat = latNum;
        payload.lon = lonNum;
      }
      setSavingOverride(true);
      setOverrideErr('');
      try {
        await apiFetch('/api/v1/network/geo-overrides', {
          method: 'PUT',
          body: JSON.stringify(payload),
        });
        setEditingKey('');
        await refreshAfterOverride();
      } catch (ex: any) {
        setOverrideErr(ex?.message || '保存位置标定失败');
      } finally {
        setSavingOverride(false);
      }
    },
    [editIp, editIata, editLocation, editLat, editLon, needCustomCoords, savingOverride, refreshAfterOverride]
  );

  const handleDeleteOverride = useCallback(async () => {
    if (!editIp || savingOverride) return;
    setSavingOverride(true);
    setOverrideErr('');
    try {
      await apiFetch(`/api/v1/network/geo-overrides?ip=${encodeURIComponent(editIp)}`, {
        method: 'DELETE',
      });
      setEditingKey('');
      await refreshAfterOverride();
    } catch (ex: any) {
      setOverrideErr(ex?.message || '恢复默认位置失败');
    } finally {
      setSavingOverride(false);
    }
  }, [editIp, savingOverride, refreshAfterOverride]);

  const renderInlineGeoEditor = (compact: boolean) => (
    <form
      onSubmit={(e) => void handleSaveOverride(e)}
      className={`${
        compact ? 'mx-2.5 mb-2 p-2.5' : 'mx-3 mb-2 ml-[42px] p-3'
      } rounded-[12px] border border-hm-caution/35 bg-hm-caution/[0.05] space-y-2.5 text-[11px]`}
    >
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0 space-y-0.5">
          <div className="flex flex-wrap items-center gap-1.5 font-semibold text-[var(--hm-text)]">
            <MapPin className="w-3.5 h-3.5 text-[#D97706] dark:text-hm-warn shrink-0" />
            <span>人工标定位置</span>
            <span className="font-mono text-[10.5px] px-1.5 py-0 rounded bg-[var(--hm-surface)] border border-[var(--hm-border)] break-all">
              {editIp}
            </span>
          </div>
          <div className="text-[10.5px] text-[var(--hm-muted)] leading-snug">
            绑定该 IP 独立存储，覆盖页面显示并直接驱动 3D 地球坐标
            {editOrigLocation ? ` · 原位置：${editOrigLocation}` : ''}
          </div>
        </div>
        <button
          type="button"
          onClick={closeGeoEditor}
          className="p-1 rounded-full text-[var(--hm-muted)] hover:text-[var(--hm-text)] hover:bg-black/5 dark:hover:bg-white/10 transition-colors cursor-pointer shrink-0"
          aria-label="关闭标定表单"
        >
          <X className="w-3.5 h-3.5" />
        </button>
      </div>

      <div className={`grid ${compact ? 'grid-cols-1' : 'grid-cols-12'} gap-2`}>
        <label className={`${compact ? '' : 'col-span-4'} space-y-1 min-w-0`}>
          <span className="block text-[10px] font-medium text-[var(--hm-muted)]">IATA 机场代码 *</span>
          <input
            type="text"
            list={IATA_DATALIST_ID}
            value={editIata}
            onChange={(e) => handleEditIataChange(e.target.value)}
            placeholder="如 SHA / PEK / HKG"
            maxLength={6}
            autoFocus
            className="w-full h-8 px-2.5 rounded-[9px] bg-[var(--hm-surface)] border border-[var(--hm-border)] focus:border-hm-focus focus:outline-none font-mono uppercase text-[11.5px] text-[var(--hm-text)]"
          />
          {matchedCatalogItem ? (
            <div className="flex items-center justify-between gap-1 text-[10px] text-hm-ok font-mono tabular-nums">
              <span className="truncate">
                ✓ {matchedCatalogItem.label} ({matchedCatalogItem.lat.toFixed(1)}, {matchedCatalogItem.lon.toFixed(1)})
              </span>
              {editLocation.trim() !== matchedCatalogItem.label && (
                <button
                  type="button"
                  onClick={() => {
                    setEditLocation(matchedCatalogItem.label);
                    setEditAutoLocation(matchedCatalogItem.label);
                  }}
                  className="text-hm-accent hover:underline font-sans shrink-0 cursor-pointer"
                >
                  填入
                </button>
              )}
            </div>
          ) : needCustomCoords ? (
            <div className="text-[10px] text-hm-warn dark:text-[#FFD60A]">
              未收录此代码，请从候选选择或补充经纬度
            </div>
          ) : (
            <div className="text-[10px] text-[var(--hm-muted)] opacity-80">支持输入筛选内置城市库</div>
          )}
        </label>

        <label className={`${compact ? '' : 'col-span-8'} space-y-1 min-w-0`}>
          <span className="block text-[10px] font-medium text-[var(--hm-muted)]">位置文字说明（覆盖页面显示）</span>
          <input
            type="text"
            value={editLocation}
            onChange={(e) => {
              setEditLocation(e.target.value);
              setOverrideErr('');
            }}
            placeholder={matchedCatalogItem ? `留空默认「${matchedCatalogItem.label}」` : '如 中国 上海市'}
            maxLength={120}
            className="w-full h-8 px-2.5 rounded-[9px] bg-[var(--hm-surface)] border border-[var(--hm-border)] focus:border-hm-focus focus:outline-none text-[11.5px] text-[var(--hm-text)]"
          />
        </label>
      </div>

      {needCustomCoords && (
        <div className="grid grid-cols-2 gap-2">
          <label className="space-y-1">
            <span className="block text-[10px] font-medium text-[var(--hm-muted)]">纬度 Lat (-90 ~ 90) *</span>
            <input
              type="number"
              step="0.0001"
              value={editLat}
              onChange={(e) => setEditLat(e.target.value)}
              placeholder="如 31.2304"
              className="w-full h-8 px-2.5 rounded-[9px] bg-[var(--hm-surface)] border border-[var(--hm-border)] focus:border-hm-focus focus:outline-none font-mono text-[11.5px] text-[var(--hm-text)]"
            />
          </label>
          <label className="space-y-1">
            <span className="block text-[10px] font-medium text-[var(--hm-muted)]">经度 Lon (-180 ~ 180) *</span>
            <input
              type="number"
              step="0.0001"
              value={editLon}
              onChange={(e) => setEditLon(e.target.value)}
              placeholder="如 121.4737"
              className="w-full h-8 px-2.5 rounded-[9px] bg-[var(--hm-surface)] border border-[var(--hm-border)] focus:border-hm-focus focus:outline-none font-mono text-[11.5px] text-[var(--hm-text)]"
            />
          </label>
        </div>
      )}

      {overrideErr && (
        <div className="text-[10.5px] text-hm-error flex items-center gap-1">
          <AlertTriangle className="w-3 h-3 shrink-0" />
          <span>{overrideErr}</span>
        </div>
      )}

      <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
        <div>
          {editWasOverridden && (
            <button
              type="button"
              disabled={savingOverride}
              onClick={() => void handleDeleteOverride()}
              className="inline-flex items-center gap-1 px-2.5 h-7 rounded-full border border-hm-negative/32 bg-hm-negative/8 text-hm-error hover:bg-hm-negative/14 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-50"
            >
              <RotateCcw className="w-3 h-3" />
              <span>恢复默认</span>
            </button>
          )}
        </div>
        <div className="flex items-center gap-1.5">
          <button
            type="button"
            disabled={savingOverride}
            onClick={closeGeoEditor}
            className="px-3 h-7 rounded-full border border-[var(--hm-border)] bg-[var(--hm-surface)] text-[var(--hm-muted)] hover:text-[var(--hm-text)] text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-50"
          >
            取消
          </button>
          <button
            type="submit"
            disabled={savingOverride}
            className="inline-flex items-center gap-1 px-3 h-7 rounded-full hm-primary hover:brightness-105 text-[11px] font-semibold transition cursor-pointer disabled:opacity-50"
          >
            {savingOverride && <RefreshCw className="w-3 h-3 animate-spin" />}
            <span>{savingOverride ? '保存中...' : '保存更正'}</span>
          </button>
        </div>
      </div>
    </form>
  );

  const handleCopyTraceSummary = useCallback(() => {
    if (!target || !activeRec) return;
    const header = `${target.sourceHostName} → ${target.cityLabel}·${target.isp} (${target.family.toUpperCase()}) | ${
      activeRec.success ? activeRec.route_label : '追踪失败'
    } | ${fmtTime(activeRec.collected_at)}`;
    const lines = hops.map((h) => {
      if (h.timeout) return `${String(h.ttl).padStart(2, ' ')}  *`;
      const locDisplay = h.geo_overridden && h.geo_override_iata
        ? `${h.location || ''} [标定:${h.geo_override_iata}]`.trim()
        : h.location || '';
      const parts = [
        String(h.ttl).padStart(2, ' '),
        h.ip || '—',
        h.asn ? `AS${h.asn}` : '',
        h.tag ? `[${h.tag}]` : '',
        locDisplay,
        [h.isp, h.org].filter(Boolean).join(' · '),
        fmtMs(h.rtt_ms),
      ].filter(Boolean);
      return parts.join('  ');
    });
    void copyWithToast([header, ...lines].join('\n'), '已复制完整路由追踪结果');
  }, [target, activeRec, hops]);

  const titleNode = target ? (
    <div className="flex items-center gap-1.5 min-w-0">
      <span className="hidden sm:flex w-7 h-7 rounded-[10px] bg-hm-accent/12 border border-hm-accent/26 items-center justify-center text-hm-accent shrink-0">
        <Route className="w-4 h-4" />
      </span>
      <span className="font-semibold tracking-tight text-sm text-[var(--hm-text)] truncate max-w-[120px] sm:max-w-[220px]">
        {target.sourceHostName}
      </span>
      <ArrowRight className="w-3.5 h-3.5 text-[var(--hm-muted)] shrink-0" />
      <span className="font-semibold tracking-tight text-sm text-[var(--hm-text)] whitespace-nowrap shrink-0">
        {target.cityLabel}·{target.isp}
      </span>
      <StatusPill tone="info" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
        {target.family === 'ipv6' ? 'IPv6' : 'IPv4'}
      </StatusPill>
      <StatusPill tone="neutral" className="hidden sm:inline-flex !px-2 !py-0 h-5 font-mono !text-[10px]">
        {target.iata}
      </StatusPill>
    </div>
  ) : null;

  const subtitleNode =
    activeRec?.target_addr || activeRec?.resolved_ip ? (
      <div className="text-[11px] text-[var(--hm-muted)] font-mono flex flex-wrap items-center gap-1.5 sm:pl-8.5">
        <span className="truncate max-w-full">{activeRec?.target_addr || '—'}</span>
        {activeRec?.resolved_ip && (
          <>
            <span className="opacity-45">→</span>
            <span className="text-hm-accent">{activeRec.resolved_ip}</span>
          </>
        )}
      </div>
    ) : undefined;

  const renderSummaryCard = () => {
    if (!activeRec) return null;
    return (
      <div className="hm-card-subtle p-3.5 space-y-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <div className="space-y-1 min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-1.5">
              <span
                className={`inline-flex items-center px-2.5 py-0.5 rounded-full text-xs font-bold border whitespace-nowrap shrink-0 ${routeBadgeClass(
                  activeRec.route_label,
                  activeRec.route_tier
                )}`}
              >
                {activeRec.success ? activeRec.route_label : '追踪失败'}
              </span>
              {hasMeaningfulRouteChange(activeRec.changed_from, activeRec.route_label, activeRec.success) && (
                <StatusPill tone="warn">
                  {activeRec.changed_from} → {activeRec.route_label}
                </StatusPill>
              )}
              {overriddenHopCount > 0 && (
                <StatusPill
                  tone="warn"
                  className="!px-2 !py-0 h-5 !text-[10px] gap-1"
                  title="当前路由包含按 IP 人工标定更正的位置，页面与 3D 地球均按标定结果生效"
                >
                  <MapPin className="w-2.5 h-2.5 shrink-0" />
                  <span>{overriddenHopCount} 处人工标定</span>
                </StatusPill>
              )}
              <span className="text-[11px] text-[var(--hm-muted)] font-mono tabular-nums inline-flex items-center gap-1 ml-auto sm:ml-1">
                <Clock className="w-3 h-3 shrink-0" />
                {fmtTime(activeRec.collected_at)}
              </span>
            </div>
            <div className="text-[11px] text-[var(--hm-muted)] break-words leading-snug">
              {activeRec.success ? activeRec.route_detail : activeRec.error || '采集失败'}
            </div>
          </div>

          <div className="grid grid-cols-3 sm:flex items-center gap-1.5 tabular-nums w-full sm:w-auto shrink-0">
            <div className="px-2.5 py-1.5 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)] text-center sm:text-right">
              <div className="text-[10px] text-[var(--hm-muted)] leading-none">跳数</div>
              <div className="text-xs font-bold text-[var(--hm-text)] mt-1">{activeRec.hop_count || hops.length}</div>
            </div>
            <div className="px-2.5 py-1.5 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)] text-center sm:text-right">
              <div className="text-[10px] text-[var(--hm-muted)] leading-none">末端延迟</div>
              <div className="text-xs font-bold text-hm-accent mt-1">
                {activeRec.final_rtt_ms > 0 ? fmtMs(activeRec.final_rtt_ms) : '—'}
              </div>
            </div>
            <div className="px-2.5 py-1.5 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)] text-center sm:text-right">
              <div className="text-[10px] text-[var(--hm-muted)] leading-none">协议</div>
              <div className="text-xs font-bold uppercase font-mono text-[var(--hm-text)] mt-1">
                {activeRec.protocol || 'tcp'}
              </div>
            </div>
          </div>
        </div>

        {activeRec.asn_path && activeRec.asn_path.length > 0 && (
          <div className="pt-2 border-t border-[var(--hm-border)] flex flex-wrap items-center gap-1 text-[10.5px]">
            <span className="text-[var(--hm-muted)] mr-0.5 whitespace-nowrap font-mono">ASN</span>
            {activeRec.asn_path.map((asn, i) => (
              <React.Fragment key={`${asn}-${i}`}>
                <StatusPill tone="neutral" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
                  {asn}
                </StatusPill>
                {i < activeRec.asn_path.length - 1 && (
                  <ChevronRight className="w-3 h-3 text-[var(--hm-muted)] shrink-0" />
                )}
              </React.Fragment>
            ))}
          </div>
        )}
      </div>
    );
  };

  const isIPv6Trace = target?.family === 'ipv6';

  // 桌面端 CLI 紧凑终端排版：看齐 NextTrace 官方等宽对齐输出（每跳单行紧凑，无冗余大圆圈与进度条）
  const renderHopsDesktopList = () => (
    <div className="hm-card-subtle overflow-hidden">
      {hops.length === 0 ? (
        <div className="p-8 text-center text-xs text-[var(--hm-muted)]">无逐跳数据</div>
      ) : (
        <div className="divide-y divide-[var(--hm-border)]/60">
          <div className="px-3 py-1.5 bg-[var(--hm-surface-2)]/60 flex items-center gap-2.5 text-[10px] font-mono text-[var(--hm-muted)] select-none">
            <span className="w-5 text-right shrink-0">#</span>
            <span className={`${isIPv6Trace ? 'w-[196px]' : 'w-[126px]'} shrink-0`}>IP</span>
            <span className="w-[124px] shrink-0">ASN / 线路</span>
            <span className="flex-1 min-w-0">位置 · 机构 / rDNS</span>
            <span className="w-[96px] text-right shrink-0">延迟</span>
          </div>
          {hops.map((hop, idx) => {
            const isLast = idx === hops.length - 1;
            const barCol = hopRttBarColor(hop.rtt_ms);
            const ipKey = `d-${hop.ttl}-${idx}`;
            const isCopied = copiedIpKey === ipKey;
            const orgText = [hop.isp, hop.org].filter(Boolean).join(' · ');
            const hasSpread =
              !hop.timeout && hop.min_rtt_ms > 0 && hop.max_rtt_ms > 0 && hop.max_rtt_ms - hop.min_rtt_ms >= 0.25;

            if (hop.timeout) {
              return (
                <div
                  key={`${hop.ttl}-${idx}`}
                  className="px-3 py-1 flex items-center gap-2.5 text-[11px] font-mono text-[var(--hm-muted)] opacity-60"
                >
                  <span className="w-5 text-right shrink-0 tabular-nums">{hop.ttl}</span>
                  <span className="flex-1">*</span>
                  <span className="w-[96px] text-right shrink-0">—</span>
                </div>
              );
            }

            const isEditing = editingKey === ipKey;

            return (
              <div key={`${hop.ttl}-${idx}`} className={isEditing ? 'bg-hm-caution/[0.025]' : ''}>
                <div className="group/hop hm-hop-row px-3 py-1.5 flex items-baseline gap-2.5 text-[11.5px] leading-snug">
                  <span
                    className={`w-5 text-right font-mono font-bold tabular-nums shrink-0 ${
                      hop.tag
                        ? 'text-hm-accent'
                        : isLast
                          ? 'text-hm-ok'
                          : 'text-[var(--hm-muted)]'
                    }`}
                  >
                    {hop.ttl}
                  </span>

                  <div className={`${isIPv6Trace ? 'w-[196px]' : 'w-[126px]'} shrink-0 min-w-0`}>
                    {hop.ip ? (
                      <button
                        type="button"
                        onClick={() => void handleCopyIp(hop.ip!, ipKey)}
                        className="group/ip inline-flex items-center gap-1 max-w-full font-mono font-semibold text-[var(--hm-text)] hover:text-hm-accent text-left transition cursor-pointer"
                        title={`点击复制 ${hop.ip}`}
                      >
                        <span className="truncate">{hop.ip}</span>
                        {isCopied ? (
                          <Check className="w-3 h-3 text-hm-ok shrink-0" />
                        ) : (
                          <Copy className="w-2.5 h-2.5 opacity-0 group-hover/ip:opacity-70 shrink-0 transition-opacity" />
                        )}
                      </button>
                    ) : (
                      <span className="font-mono text-[var(--hm-muted)]">—</span>
                    )}
                  </div>

                  <div className="w-[124px] shrink-0 flex items-center gap-1 min-w-0 font-mono">
                    {hop.asn ? (
                      <span className={`text-[11px] font-semibold whitespace-nowrap ${hopAsnTextClass(hop.asn, hop.tag)}`}>
                        AS{hop.asn}
                      </span>
                    ) : (
                      <span className="text-[10.5px] text-[var(--hm-muted)] opacity-45">—</span>
                    )}
                    {hop.tag && (
                      <span
                        className={`px-1.5 py-0 rounded-full border font-mono text-[10px] font-semibold leading-4 whitespace-nowrap shrink-0 ${hopTagClass(
                          hop.tag
                        )}`}
                      >
                        {hop.tag}
                      </span>
                    )}
                  </div>

                  <div className="flex-1 min-w-0 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px]">
                    {hop.location && (
                      <span className={hop.geo_overridden ? 'text-[var(--hm-text)] font-medium' : 'text-[var(--hm-text)]'}>
                        {hop.location}
                      </span>
                    )}
                    {hop.ip && hop.geo_overridden && (
                      <button
                        type="button"
                        onClick={() => openGeoEditor(ipKey, hop)}
                        className="inline-flex items-center gap-0.5 px-1.5 py-0 h-4 rounded-full border border-hm-caution/38 bg-hm-caution/14 text-hm-warn font-mono text-[9.5px] font-semibold leading-none hover:brightness-95 dark:hover:brightness-110 transition cursor-pointer shrink-0"
                        title={`已人工标定 (${hop.geo_override_iata || ''})${
                          hop.orig_location ? ` · 原位置：${hop.orig_location}` : ''
                        } · 点击修改或恢复`}
                        aria-label={`修改第 ${hop.ttl} 跳 IP ${hop.ip} 的人工位置标定`}
                      >
                        <MapPin className="w-2.5 h-2.5 shrink-0" />
                        <span>{hop.geo_override_iata || '已标定'}</span>
                      </button>
                    )}
                    {hop.ip && !hop.geo_overridden && (
                      <button
                        type="button"
                        onClick={() => openGeoEditor(ipKey, hop)}
                        className={`inline-flex items-center justify-center w-4 h-4 rounded text-[var(--hm-muted)] hover:text-hm-accent hover:bg-hm-accent/10 transition cursor-pointer shrink-0 ${
                          isEditing ? 'opacity-100 text-hm-accent' : 'opacity-0 group-hover/hop:opacity-80 focus-visible:opacity-100'
                        }`}
                        title="人工标定更正此 IP 地理位置"
                        aria-label={`标定第 ${hop.ttl} 跳 IP ${hop.ip} 的地理位置`}
                      >
                        <Pencil className="w-2.5 h-2.5" />
                      </button>
                    )}
                    {orgText && <span className="text-[var(--hm-muted)]">{orgText}</span>}
                    {hop.hostname && hop.hostname !== hop.ip && (
                      <span className="font-mono text-[10.5px] text-[var(--hm-muted)] opacity-75 break-all">
                        {hop.hostname}
                      </span>
                    )}
                  </div>

                  <div className="w-[96px] text-right shrink-0 font-mono tabular-nums">
                    <span className="font-semibold" style={{ color: barCol }}>
                      {fmtMs(hop.rtt_ms)}
                    </span>
                    {hop.loss_pct > 0 ? (
                      <div className="text-[10px] text-hm-error leading-tight">
                        PLR {hop.loss_pct.toFixed(0)}%
                      </div>
                    ) : hasSpread ? (
                      <div className="text-[9.5px] text-[var(--hm-muted)] opacity-75 leading-tight">
                        {hop.min_rtt_ms.toFixed(1)}~{hop.max_rtt_ms.toFixed(1)}
                      </div>
                    ) : null}
                  </div>
                </div>
                {isEditing && renderInlineGeoEditor(false)}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );

  // 窄屏 / 移动端紧凑 CLI 列表：单容器细分割线 + 2 行等宽对齐，去大圆圈与进度条，首屏容纳 2~3 倍跳数
  const renderHopsMobileCards = () => {
    if (hops.length === 0) {
      return <div className="hm-card-subtle p-6 text-center text-xs text-[var(--hm-muted)]">无逐跳数据</div>;
    }
    return (
      <div className="hm-card-subtle divide-y divide-[var(--hm-border)]/65 overflow-hidden">
        {hops.map((hop, idx) => {
          const isLast = idx === hops.length - 1;
          const barCol = hopRttBarColor(hop.rtt_ms);
          const ipKey = `m-${hop.ttl}-${idx}`;
          const isCopied = copiedIpKey === ipKey;
          const orgText = [hop.isp, hop.org].filter(Boolean).join(' · ');

          if (hop.timeout) {
            return (
              <div
                key={`${hop.ttl}-${idx}`}
                className="px-2.5 py-1 flex items-center gap-2 text-[11px] font-mono text-[var(--hm-muted)] opacity-60"
              >
                <span className="w-5 text-right shrink-0 tabular-nums">{hop.ttl}</span>
                <span className="flex-1">*</span>
                <span className="shrink-0">—</span>
              </div>
            );
          }

          const isEditing = editingKey === ipKey;

          return (
            <div key={`${hop.ttl}-${idx}`} className={isEditing ? 'bg-hm-caution/[0.025]' : ''}>
              <div className="hm-hop-row px-2.5 py-1.5 space-y-0.5 text-[11.5px] leading-snug">
                {/* 首行：跳号 + IP（点击复制） + 右侧 RTT & 丢包 */}
                <div className="flex items-baseline justify-between gap-2">
                  <div className="flex items-baseline gap-2 min-w-0 flex-1">
                    <span
                      className={`w-5 text-right font-mono font-bold tabular-nums shrink-0 ${
                        hop.tag
                          ? 'text-hm-accent'
                          : isLast
                            ? 'text-hm-ok'
                            : 'text-[var(--hm-muted)]'
                      }`}
                    >
                      {hop.ttl}
                    </span>

                    {hop.ip ? (
                      <button
                        type="button"
                        onClick={() => void handleCopyIp(hop.ip!, ipKey)}
                        className="inline-flex items-center gap-1 min-w-0 font-mono font-semibold text-[var(--hm-text)] active:text-hm-accent break-all text-left cursor-pointer"
                        aria-label={`复制第 ${hop.ttl} 跳 IP ${hop.ip}`}
                      >
                        <span className="select-all">{hop.ip}</span>
                        {isCopied ? (
                          <Check className="w-3 h-3 text-hm-ok shrink-0" />
                        ) : (
                          <Copy className="w-2.5 h-2.5 text-[var(--hm-muted)] opacity-55 shrink-0" />
                        )}
                      </button>
                    ) : (
                      <span className="font-mono text-[var(--hm-muted)]">—</span>
                    )}
                  </div>

                  <div className="inline-flex items-baseline gap-1.5 font-mono tabular-nums shrink-0">
                    {hop.loss_pct > 0 && (
                      <span className="text-[10px] text-hm-error">
                        PLR {hop.loss_pct.toFixed(0)}%
                      </span>
                    )}
                    <span className="font-bold" style={{ color: barCol }}>
                      {fmtMs(hop.rtt_ms)}
                    </span>
                  </div>
                </div>

                {/* 次行（与 IP 左对齐）：ASN + 标签 + 地理位置（含人工标定图标/按钮）+ 机构 + rDNS 紧凑流式展示 */}
                {(hop.asn || hop.tag || hop.location || hop.ip || orgText || (hop.hostname && hop.hostname !== hop.ip)) && (
                  <div className="pl-7 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] leading-snug">
                    {hop.asn && (
                      <span className={`font-mono font-semibold whitespace-nowrap ${hopAsnTextClass(hop.asn, hop.tag)}`}>
                        AS{hop.asn}
                      </span>
                    )}
                    {hop.tag && (
                      <span
                        className={`px-1.5 py-0 rounded-full border font-mono text-[10px] font-semibold leading-4 whitespace-nowrap ${hopTagClass(
                          hop.tag
                        )}`}
                      >
                        {hop.tag}
                      </span>
                    )}
                    {hop.location && (
                      <span className={hop.geo_overridden ? 'text-[var(--hm-text)] font-medium' : 'text-[var(--hm-text)] opacity-90'}>
                        {hop.location}
                      </span>
                    )}
                    {hop.ip && hop.geo_overridden && (
                      <button
                        type="button"
                        onClick={() => openGeoEditor(ipKey, hop)}
                        className="inline-flex items-center gap-0.5 px-1.5 py-0 h-4 rounded-full border border-hm-caution/38 bg-hm-caution/14 text-hm-warn font-mono text-[9.5px] font-semibold leading-none cursor-pointer shrink-0"
                        title={`已人工标定 (${hop.geo_override_iata || ''})${
                          hop.orig_location ? ` · 原位置：${hop.orig_location}` : ''
                        } · 点击修改或恢复`}
                        aria-label={`修改第 ${hop.ttl} 跳 IP ${hop.ip} 的人工位置标定`}
                      >
                        <MapPin className="w-2.5 h-2.5 shrink-0" />
                        <span>{hop.geo_override_iata || '已标定'}</span>
                      </button>
                    )}
                    {hop.ip && !hop.geo_overridden && (
                      <button
                        type="button"
                        onClick={() => openGeoEditor(ipKey, hop)}
                        className={`inline-flex items-center gap-0.5 px-1 h-4 rounded text-[10px] text-[var(--hm-muted)] active:text-hm-accent cursor-pointer shrink-0 ${
                          isEditing ? 'opacity-100 text-hm-accent' : 'opacity-55'
                        }`}
                        title="人工标定更正此 IP 地理位置"
                        aria-label={`标定第 ${hop.ttl} 跳 IP ${hop.ip} 的地理位置`}
                      >
                        <Pencil className="w-2.5 h-2.5" />
                      </button>
                    )}
                    {orgText && <span className="text-[var(--hm-muted)]">{orgText}</span>}
                    {hop.hostname && hop.hostname !== hop.ip && (
                      <span className="font-mono text-[10px] text-[var(--hm-muted)] opacity-75 break-all">
                        {hop.hostname}
                      </span>
                    )}
                  </div>
                )}
              </div>
              {isEditing && renderInlineGeoEditor(true)}
            </div>
          );
        })}
      </div>
    );
  };

  const historyGroups = useMemo(() => groupConsecutiveTraceHistory(history), [history]);
  const hasMergedGroups = historyGroups.length < history.length;

  const toggleHistoryGroup = useCallback((groupKey: string) => {
    setExpandedGroups((prev) => ({ ...prev, [groupKey]: !prev[groupKey] }));
  }, []);

  const renderHistoryList = (switchToCurrentOnPick: boolean) => {
    const pickRec = (recId: number) => {
      setSelectedId(recId);
      setEditingKey('');
      setOverrideErr('');
      if (switchToCurrentOnPick) setActiveTab('current');
    };

    return (
      <div className="space-y-2">
        {historyGroups.length === 0 ? (
          <div className="hm-card-subtle p-6 text-center text-xs text-[var(--hm-muted)]">暂无记录</div>
        ) : (
          historyGroups.map((grp, grpIdx) => {
            const rec = grp.latest;
            const isMerged = grp.count > 1;
            const isExpanded = Boolean(expandedGroups[grp.key]);
            const selectedInGroup = grp.items.find((it) => it.id === activeRec?.id) || null;
            const isSel = Boolean(selectedInGroup);
            const prevGrp = grpIdx > 0 ? historyGroups[grpIdx - 1] : null;
            const nextGrp = grpIdx + 1 < historyGroups.length ? historyGroups[grpIdx + 1] : null;
            const curLabelUp = (rec.route_label || '').trim().toUpperCase();
            const splitSameLabelNeighbor =
              rec.success &&
              Boolean(curLabelUp) &&
              ((prevGrp?.latest.success &&
                (prevGrp.latest.route_label || '').trim().toUpperCase() === curLabelUp &&
                (prevGrp.latest.protocol || 'tcp').toLowerCase() === (rec.protocol || 'tcp').toLowerCase()) ||
                (nextGrp?.latest.success &&
                  (nextGrp.latest.route_label || '').trim().toUpperCase() === curLabelUp &&
                  (nextGrp.latest.protocol || 'tcp').toLowerCase() === (rec.protocol || 'tcp').toLowerCase()));
            const showTransitHint = Boolean(splitSameLabelNeighbor && grp.distinctRoutePath);
            const singleHeld = !isMerged && isStabilizedTraceRecord(rec);

            if (!isMerged) {
              return (
                <button
                  type="button"
                  key={rec.id}
                  onClick={() => pickRec(rec.id)}
                  className={`w-full text-left p-3 min-h-[44px] rounded-[16px] border transition space-y-1.5 bg-[var(--hm-surface)] cursor-pointer ${
                    isSel
                      ? 'border-hm-accent ring-1 ring-hm-focus/30'
                      : 'border-[var(--hm-border)] hover:border-hm-accent/45'
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 min-w-0 flex-wrap">
                      {rec.success ? (
                        <CheckCircle2 className="w-3.5 h-3.5 text-hm-ok shrink-0" />
                      ) : (
                        <AlertTriangle className="w-3.5 h-3.5 text-hm-error shrink-0" />
                      )}
                      <span
                        className={`inline-flex items-center px-2 py-0.5 rounded-full text-[11px] font-bold border whitespace-nowrap shrink-0 ${routeBadgeClass(
                          rec.route_label,
                          rec.route_tier
                        )}`}
                      >
                        {rec.success ? rec.route_label : '失败'}
                      </span>
                      {grp.isLatestOverall && (
                        <StatusPill tone="info" className="!px-1.5 !py-0 h-4 !text-[10px]">
                          最新
                        </StatusPill>
                      )}
                      {singleHeld && (
                        <StatusPill
                          tone="neutral"
                          className="!px-1.5 !py-0 h-4 !text-[9.5px]"
                          title={rec.route_detail || '部分跳点无回复，沿用前序状态'}
                        >
                          缺跳沿用
                        </StatusPill>
                      )}
                    </div>
                    <span className="text-[11px] font-mono text-[var(--hm-text)] tabular-nums shrink-0">
                      {rec.final_rtt_ms > 0 ? fmtMs(rec.final_rtt_ms) : '—'}
                    </span>
                  </div>

                  {showTransitHint && (
                    <div
                      className="text-[10px] text-[var(--hm-muted)] truncate font-mono"
                      title={grp.distinctRoutePath}
                    >
                      {grp.distinctRoutePath}
                    </div>
                  )}

                  {grp.changedFrom && (
                    <StatusPill tone="warn" className="!text-[10px]">
                      {grp.changedFrom} → {rec.route_label}
                    </StatusPill>
                  )}

                  <div className="flex items-center justify-between text-[10px] text-[var(--hm-muted)] font-mono tabular-nums">
                    <span>{fmtTime(rec.collected_at)}</span>
                    <span>
                      {rec.hop_count} 跳 · {(rec.protocol || 'tcp').toUpperCase()}
                    </span>
                  </div>
                </button>
              );
            }

            const hopText =
              grp.minHops > 0 && grp.maxHops > grp.minHops
                ? `${grp.minHops}–${grp.maxHops} 跳`
                : `${rec.hop_count} 跳`;
            const hasRttSpread = grp.minRttMs > 0 && grp.maxRttMs - grp.minRttMs >= 1;
            const rttRangeText = hasRttSpread
              ? `${Math.round(grp.minRttMs)}–${Math.round(grp.maxRttMs)} ms`
              : '';
            const spanLabel = formatTraceGroupTimeRange(grp.oldest.collected_at, grp.latest.collected_at);
            const nonLatestSelected = selectedInGroup && selectedInGroup.id !== rec.id ? selectedInGroup : null;

            return (
              <div
                key={grp.key}
                className={`rounded-[16px] border transition overflow-hidden bg-[var(--hm-surface)] ${
                  isSel
                    ? 'border-hm-accent ring-1 ring-hm-focus/30'
                    : 'border-[var(--hm-border)] hover:border-hm-accent/45'
                }`}
              >
                <button
                  type="button"
                  onClick={() => pickRec(rec.id)}
                  className="w-full text-left p-3 min-h-[44px] space-y-1.5 cursor-pointer"
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 min-w-0 flex-wrap">
                      {rec.success ? (
                        <CheckCircle2 className="w-3.5 h-3.5 text-hm-ok shrink-0" />
                      ) : (
                        <AlertTriangle className="w-3.5 h-3.5 text-hm-error shrink-0" />
                      )}
                      <span
                        className={`inline-flex items-center px-2 py-0.5 rounded-full text-[11px] font-bold border whitespace-nowrap shrink-0 ${routeBadgeClass(
                          rec.route_label,
                          rec.route_tier
                        )}`}
                      >
                        {rec.success ? rec.route_label : '失败'}
                      </span>
                      {grp.isLatestOverall && (
                        <StatusPill tone="info" className="!px-1.5 !py-0 h-4 !text-[10px]">
                          最新
                        </StatusPill>
                      )}
                      <StatusPill
                        tone="neutral"
                        className="!px-1.5 !py-0 h-4 font-mono !text-[10px]"
                        title={`连续 ${grp.count} 次追踪路径一致${grp.daySpan > 1 ? `（跨 ${grp.daySpan} 天）` : ''}`}
                      >
                        ×{grp.count}
                      </StatusPill>
                    </div>
                    <div className="text-right shrink-0 font-mono tabular-nums leading-tight">
                      <div className="text-[11px] text-[var(--hm-text)]">
                        {rec.final_rtt_ms > 0 ? fmtMs(rec.final_rtt_ms) : '—'}
                      </div>
                      {rttRangeText && (
                        <div className="text-[9.5px] text-[var(--hm-muted)]">{rttRangeText}</div>
                      )}
                    </div>
                  </div>

                  {showTransitHint && (
                    <div
                      className="text-[10px] text-[var(--hm-muted)] truncate font-mono"
                      title={grp.distinctRoutePath}
                    >
                      {grp.distinctRoutePath}
                    </div>
                  )}

                  {grp.changedFrom && (
                    <StatusPill tone="warn" className="!text-[10px]">
                      {grp.changedFrom} → {rec.route_label}
                    </StatusPill>
                  )}

                  <div className="flex items-center justify-between gap-2 text-[10px] text-[var(--hm-muted)] font-mono tabular-nums">
                    <span className="truncate">
                      {spanLabel}
                      {grp.daySpan > 1 ? ` · ${grp.daySpan} 天` : ''}
                    </span>
                    <span className="shrink-0">
                      {hopText} · {(rec.protocol || 'tcp').toUpperCase()}
                    </span>
                  </div>
                </button>

                <button
                  type="button"
                  onClick={() => toggleHistoryGroup(grp.key)}
                  aria-expanded={isExpanded}
                  className="w-full px-3 py-1.5 border-t border-[var(--hm-border)]/70 bg-[var(--hm-surface-2)]/50 hover:bg-[var(--hm-surface-2)] text-[10.5px] text-[var(--hm-muted)] hover:text-[var(--hm-text)] flex items-center justify-between gap-2 transition cursor-pointer"
                >
                  <span className="truncate">
                    {isExpanded
                      ? `收起 ${grp.count} 次相同路径记录`
                      : nonLatestSelected
                        ? `已选 ${fmtTime(nonLatestSelected.collected_at)} · 展开 ${grp.count} 次`
                        : `展开 ${grp.count} 次相同路径记录`}
                  </span>
                  <ChevronDown
                    className={`w-3.5 h-3.5 shrink-0 transition-transform duration-200 ${
                      isExpanded ? 'rotate-180' : ''
                    }`}
                  />
                </button>

                {isExpanded && (
                  <div className="divide-y divide-[var(--hm-border)]/50 border-t border-[var(--hm-border)]/60 bg-[var(--hm-surface-2)]/25">
                    {grp.items.map((item, subIdx) => {
                      const subSel = activeRec?.id === item.id;
                      const isOriginChange =
                        subIdx === grp.items.length - 1 && Boolean(grp.changedFrom);
                      const isHeldItem = isStabilizedTraceRecord(item);
                      return (
                        <button
                          type="button"
                          key={item.id}
                          onClick={() => pickRec(item.id)}
                          title={isHeldItem ? item.route_detail : undefined}
                          className={`w-full text-left px-3 py-2 flex items-center justify-between gap-2 text-[10.5px] font-mono tabular-nums transition cursor-pointer ${
                            subSel
                              ? 'bg-hm-accent/10 text-hm-accent font-semibold'
                              : 'text-[var(--hm-text-secondary)] hover:bg-[var(--hm-surface-2)]/80'
                          }`}
                        >
                          <span className="inline-flex items-center gap-1.5 min-w-0">
                            <span
                              className={`size-1.5 rounded-full shrink-0 ${
                                subSel
                                  ? 'bg-hm-accent'
                                  : item.success
                                    ? 'bg-hm-positive/70'
                                    : 'bg-hm-negative/75'
                              }`}
                            />
                            <span className="truncate">{fmtTime(item.collected_at)}</span>
                            {grp.isLatestOverall && subIdx === 0 && (
                              <span className="text-[9.5px] font-sans text-hm-accent shrink-0">
                                最新
                              </span>
                            )}
                            {isHeldItem && (
                              <span
                                className="text-[9.5px] font-sans text-[var(--hm-muted)] px-1 py-0 rounded bg-black/[0.05] dark:bg-white/[0.08] shrink-0"
                                title={item.route_detail}
                              >
                                缺跳沿用
                              </span>
                            )}
                            {isOriginChange && (
                              <span className="text-[9.5px] font-sans text-hm-warn shrink-0">
                                变更起点
                              </span>
                            )}
                          </span>
                          <span className="shrink-0 whitespace-nowrap text-[var(--hm-muted)]">
                            <span className={subSel ? 'text-hm-accent' : 'text-[var(--hm-text)]'}>
                              {item.final_rtt_ms > 0 ? fmtMs(item.final_rtt_ms) : '—'}
                            </span>
                            <span className="mx-1 opacity-40">·</span>
                            <span>{item.hop_count} 跳</span>
                          </span>
                        </button>
                      );
                    })}
                  </div>
                )}
              </div>
            );
          })
        )}
      </div>
    );
  };

  const renderCurrentBody = (mobileCards: boolean) => {
    if (loading && !activeRec) {
      return (
        <div className="h-56 flex items-center justify-center gap-2 text-xs text-[var(--hm-muted)]">
          <RefreshCw className="w-4 h-4 animate-spin text-hm-accent" />
          加载中...
        </div>
      );
    }
    if (!activeRec) {
      return (
        <div className="h-56 flex flex-col items-center justify-center gap-3 text-center">
          <Route className="w-7 h-7 text-[var(--hm-muted)]" />
          <div className="text-xs text-[var(--hm-muted)]">暂无路由记录</div>
          {!isCompactLayout && (
            <GlassButton
              size="sm"
              material="tinted"
              onClick={runNow}
              disabled={running}
              className="hm-primary"
            >
              立即追踪
            </GlassButton>
          )}
        </div>
      );
    }
    return (
      <>
        {renderSummaryCard()}
        {mobileCards ? renderHopsMobileCards() : renderHopsDesktopList()}
      </>
    );
  };

  return (
    <Sheet
      open={Boolean(target)}
      onClose={onClose}
      variant="full"
      desktop="dialog"
      desktopMaxWidth="max-w-6xl"
      title={titleNode}
      subtitle={subtitleNode}
      headerActions={
        !isCompactLayout ? (
          <div className="flex items-center gap-2">
            {activeRec && hops.length > 0 && (
              <GlassButton
                size="sm"
                icon={<Copy />}
                iconPosition="start"
                onClick={handleCopyTraceSummary}
                title="复制完整逐跳路由文本"
                className="!px-3"
              >
                复制
              </GlassButton>
            )}
            <GlassButton
              size="sm"
              material="tinted"
              icon={<RefreshCw className={running ? 'animate-spin' : ''} />}
              iconPosition="start"
              onClick={runNow}
              disabled={running}
              className="hm-primary !px-3.5"
            >
              {running ? '追踪中...' : '立即追踪'}
            </GlassButton>
          </div>
        ) : activeRec && hops.length > 0 ? (
          <GlassButton
            size="sm"
            icon={<Copy />}
            onClick={handleCopyTraceSummary}
            className="w-8 !px-0"
            title="复制完整逐跳路由文本"
            aria-label="复制完整路由追踪结果"
          />
        ) : undefined
      }
      footer={
        isCompactLayout ? (
          <GlassButton
            size="lg"
            material="tinted"
            icon={<RefreshCw className={running ? 'animate-spin' : ''} />}
            iconPosition="start"
            onClick={runNow}
            disabled={running}
            className="w-full hm-primary"
          >
            {running ? '正在重新追踪...' : '重新追踪'}
          </GlassButton>
        ) : undefined
      }
      bodyClassName={isCompactLayout ? 'space-y-3.5' : '!p-0 !overflow-hidden flex flex-col'}
    >
      {iataCatalog.length > 0 && (
        <datalist id={IATA_DATALIST_ID}>
          {iataCatalog.map((item) => (
            <option key={item.code} value={item.code}>
              {item.code} · {item.label}
            </option>
          ))}
        </datalist>
      )}

      {err && (
        <div
          className={`${
            isCompactLayout ? '' : 'mx-5 mt-3'
          } p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs flex items-center gap-2 shrink-0`}
        >
          <AlertTriangle className="w-4 h-4 shrink-0" />
          <span className="break-all">{err}</span>
        </div>
      )}

      {isCompactLayout ? (
        /* 移动端 / 窄屏：单一滚动 + 分段「本次路由 | 历史变更」，彻底消除双滚压扁 */
        <div className="space-y-3.5">
          <SegmentedControl
            fill
            size="sm"
            value={activeTab}
            onChange={setActiveTab}
            options={[
              {
                value: 'current',
                label: `本次路由${activeRec ? ` (${activeRec.hop_count || hops.length}跳)` : ''}`,
              },
              {
                value: 'history',
                label: `历史变更${
                  history.length > 0
                    ? ` (${hasMergedGroups ? `${historyGroups.length}/${history.length}` : history.length})`
                    : ''
                }`,
              },
            ]}
          />

          {activeTab === 'current' ? renderCurrentBody(true) : renderHistoryList(true)}
        </div>
      ) : (
        /* PC ≥1024px：保留原有双栏布局，左右独立滚动零回归 */
        <div className="flex-1 min-h-0 grid grid-cols-12 overflow-hidden">
          <div className="col-span-8 p-5 overflow-y-auto space-y-4 border-r border-[var(--hm-border)]">
            {renderCurrentBody(false)}
          </div>
          <div className="col-span-4 p-4 overflow-y-auto hm-drawer-aside space-y-2.5">
            <div className="flex items-center justify-between text-xs px-0.5">
              <span className="font-semibold text-[var(--hm-text)] inline-flex items-center gap-1.5">
                <History className="w-3.5 h-3.5 text-hm-accent" /> 历史记录
              </span>
              <StatusPill
                tone="neutral"
                className="!px-2 !py-0 h-4 font-mono !text-[10px]"
                title={hasMergedGroups ? `已将连续相同路径合并为 ${historyGroups.length} 段（共 ${history.length} 次追踪）` : undefined}
              >
                {hasMergedGroups ? `${historyGroups.length} 段 · ${history.length} 次` : history.length}
              </StatusPill>
            </div>
            {renderHistoryList(false)}
          </div>
        </div>
      )}
    </Sheet>
  );
};
