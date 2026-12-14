import React, { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { Calendar, ChevronDown, ChevronLeft, ChevronRight, Clock, RefreshCw, Search, ZoomOut } from 'lucide-react';
import {
  GlassButton,
  GlassButtonGroup,
  GlassButtonGroupItem,
  GlassButtonGroupSeparator,
  GlassInput,
} from '@/components/ui/GlassPrimitives';
import { useIsMobile } from '../hooks/useMediaQuery';
import { Sheet } from './ui/Sheet';
import { SegmentedControl } from './SegmentedControl';

export interface TimeRangeValue {
  /** Grafana 风格时间表达式，例如 "now-1h"、"now/d" 或绝对本地时间 "2026-11-30 00:00:00" */
  fromExpr: string;
  toExpr: string;
  /** 预设展示文案（自定义绝对范围为空，自动格式化） */
  label?: string;
}

export interface ResolvedTimeRange {
  fromMs: number;
  toMs: number;
  spanMs: number;
  isRelative: boolean;
}

interface PresetItem {
  label: string;
  shortLabel?: string;
  fromExpr: string;
  toExpr: string;
  keywords?: string;
}

export const GRAFANA_PRESETS: PresetItem[] = [
  { label: '近 5 分钟', shortLabel: '5m', fromExpr: 'now-5m', toExpr: 'now', keywords: '5m 5min' },
  { label: '近 15 分钟', shortLabel: '15m', fromExpr: 'now-15m', toExpr: 'now', keywords: '15m 15min' },
  { label: '近 30 分钟', shortLabel: '30m', fromExpr: 'now-30m', toExpr: 'now', keywords: '30m 30min' },
  { label: '近 1 小时', shortLabel: '1h', fromExpr: 'now-1h', toExpr: 'now', keywords: '1h 60m' },
  { label: '近 3 小时', shortLabel: '3h', fromExpr: 'now-3h', toExpr: 'now', keywords: '3h' },
  { label: '近 6 小时', shortLabel: '6h', fromExpr: 'now-6h', toExpr: 'now', keywords: '6h' },
  { label: '近 12 小时', shortLabel: '12h', fromExpr: 'now-12h', toExpr: 'now', keywords: '12h' },
  { label: '近 24 小时', shortLabel: '24h', fromExpr: 'now-24h', toExpr: 'now', keywords: '24h 1d' },
  { label: '近 2 天', shortLabel: '2d', fromExpr: 'now-2d', toExpr: 'now', keywords: '2d 48h' },
  { label: '近 7 天', shortLabel: '7d', fromExpr: 'now-7d', toExpr: 'now', keywords: '7d 1w' },
  { label: '近 30 天', shortLabel: '30d', fromExpr: 'now-30d', toExpr: 'now', keywords: '30d 1M' },
  { label: '今天 (至今)', shortLabel: '今天', fromExpr: 'now/d', toExpr: 'now', keywords: 'today' },
  { label: '昨天', shortLabel: '昨天', fromExpr: 'now-1d/d', toExpr: 'now/d', keywords: 'yesterday' },
  { label: '本周 (至今)', shortLabel: '本周', fromExpr: 'now/w', toExpr: 'now', keywords: 'week' },
];

const MOBILE_PRIMARY_PRESET_KEYS = new Set([
  'now-15m|now',
  'now-1h|now',
  'now-6h|now',
  'now-12h|now',
  'now-24h|now',
  'now-7d|now',
  'now-30d|now',
  'now/d|now',
  'now-1d/d|now/d',
]);

export const TIME_RANGE_REFRESH_OPTIONS: Array<{ sec: number; label: string; shortLabel: string }> = [
  { sec: 0, label: '关闭', shortLabel: '关' },
  { sec: 10, label: '10s', shortLabel: '10s' },
  { sec: 15, label: '15s', shortLabel: '15s' },
  { sec: 30, label: '30s', shortLabel: '30s' },
  { sec: 60, label: '1m', shortLabel: '1m' },
  { sec: 300, label: '5m', shortLabel: '5m' },
];

const REFRESH_OPTIONS = TIME_RANGE_REFRESH_OPTIONS;

const UNIT_MS: Record<string, number> = {
  s: 1000,
  m: 60 * 1000,
  h: 3600 * 1000,
  d: 24 * 3600 * 1000,
  w: 7 * 24 * 3600 * 1000,
  M: 30 * 24 * 3600 * 1000,
};

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

export function formatLocalDateTime(ms: number, withSec = true): string {
  const d = new Date(ms);
  const date = `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
  const time = withSec
    ? `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`
    : `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  return `${date} ${time}`;
}

/** 将毫秒起止时间转换为 TimeRangeValue（供图表拖拽框选直接更新全局时间范围） */
export function timeRangeFromMs(fromMs: number, toMs: number): TimeRangeValue {
  const start = Math.min(fromMs, toMs);
  const end = Math.max(fromMs, toMs);
  return {
    fromExpr: formatLocalDateTime(start, true),
    toExpr: formatLocalDateTime(end, true),
  };
}

export function toDatetimeLocalInput(ms: number): string {
  const d = new Date(ms);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}T${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

/** 解析单个 Grafana 时间表达式（如 now, now-90m, now-1d/d, now/w, 2026-11-30 00:00:00） */
export function parseGrafanaTimeExpr(raw: string, nowMs = Date.now(), roundUp = false): number | null {
  const s = (raw || '').trim();
  if (!s) return null;

  // 1. 相对表达式：now([+-]\d+[smhdwM])*(/[mhdw])?
  const relMatch = s.match(/^now((?:[+-]\d+[smhdwM])*)(?:\/([mhdw]))?$/);
  if (relMatch) {
    let ts = nowMs;
    const ops = relMatch[1] || '';
    const opRe = /([+-])(\d+)([smhdwM])/g;
    let m: RegExpExecArray | null;
    while ((m = opRe.exec(ops)) !== null) {
      const sign = m[1] === '-' ? -1 : 1;
      const val = parseInt(m[2], 10);
      const unitMs = UNIT_MS[m[3]];
      if (!unitMs || !Number.isFinite(val)) return null;
      ts += sign * val * unitMs;
    }
    const roundUnit = relMatch[2];
    if (roundUnit) {
      const d = new Date(ts);
      if (roundUnit === 'm') {
        d.setSeconds(roundUp ? 59 : 0, roundUp ? 999 : 0);
      } else if (roundUnit === 'h') {
        d.setMinutes(roundUp ? 59 : 0, roundUp ? 59 : 0, roundUp ? 999 : 0);
      } else if (roundUnit === 'd') {
        d.setHours(roundUp ? 23 : 0, roundUp ? 59 : 0, roundUp ? 59 : 0, roundUp ? 999 : 0);
      } else if (roundUnit === 'w') {
        const day = d.getDay();
        const diffToMon = (day + 6) % 7;
        d.setDate(d.getDate() - diffToMon + (roundUp ? 6 : 0));
        d.setHours(roundUp ? 23 : 0, roundUp ? 59 : 0, roundUp ? 59 : 0, roundUp ? 999 : 0);
      }
      ts = d.getTime();
    }
    return ts;
  }

  // 2. 纯数字毫秒/秒时间戳
  if (/^\d{10,13}$/.test(s)) {
    const n = Number(s);
    return s.length <= 10 ? n * 1000 : n;
  }

  // 3. 本地日期时间或 ISO 8601
  const norm = s.includes('T') ? s : s.replace(' ', 'T');
  const parsed = Date.parse(norm);
  if (Number.isFinite(parsed)) {
    return parsed;
  }
  return null;
}

export function isRelativeExpr(expr: string): boolean {
  return /^now([+-/]|$)/.test((expr || '').trim());
}

export function resolveTimeRange(range: TimeRangeValue, nowMs = Date.now()): ResolvedTimeRange {
  const f = parseGrafanaTimeExpr(range.fromExpr, nowMs, false);
  const t = parseGrafanaTimeExpr(range.toExpr, nowMs, false);
  const toMs = t && Number.isFinite(t) ? t : nowMs;
  const fromMs = f && Number.isFinite(f) && f < toMs ? f : toMs - 3600 * 1000;
  return {
    fromMs,
    toMs,
    spanMs: Math.max(1000, toMs - fromMs),
    isRelative: isRelativeExpr(range.fromExpr) || isRelativeExpr(range.toExpr),
  };
}

/** 将相对时间窗的 fromMs 与 toMs 向下对齐到 bucketMs 整数倍，提升缓存与 ETag/304 复用命中率 */
export function alignRelativeTimeWindow<T extends { fromMs: number; toMs: number; isRelative: boolean }>(
  win: T,
  bucketMs = 15_000
): T {
  if (!win.isRelative || !Number.isFinite(bucketMs) || bucketMs <= 0) return win;
  const alignedFrom = Math.floor(win.fromMs / bucketMs) * bucketMs;
  const alignedTo = Math.floor(win.toMs / bucketMs) * bucketMs;
  const safeFrom = alignedFrom < alignedTo ? alignedFrom : alignedTo - bucketMs;
  if ('spanMs' in win) {
    return {
      ...win,
      fromMs: safeFrom,
      toMs: alignedTo,
      spanMs: Math.max(1000, alignedTo - safeFrom),
    };
  }
  return {
    ...win,
    fromMs: safeFrom,
    toMs: alignedTo,
  };
}

export function formatTimeRangeButtonLabel(range: TimeRangeValue): string {
  if (range.label) return range.label;
  const preset = GRAFANA_PRESETS.find((p) => p.fromExpr === range.fromExpr && p.toExpr === range.toExpr);
  if (preset) return preset.label;
  if (isRelativeExpr(range.fromExpr) && range.toExpr === 'now') {
    const m = range.fromExpr.match(/^now-(\d+)([smhdwM])$/);
    if (m) {
      const unitNames: Record<string, string> = { s: '秒', m: '分钟', h: '小时', d: '天', w: '周', M: '月' };
      return `近 ${m[1]} ${unitNames[m[2]] || m[2]}`;
    }
    return `${range.fromExpr} ~ now`;
  }
  const f = parseGrafanaTimeExpr(range.fromExpr);
  const t = parseGrafanaTimeExpr(range.toExpr);
  if (f && t) {
    const df = new Date(f);
    const dt = new Date(t);
    const sameDay =
      df.getFullYear() === dt.getFullYear() &&
      df.getMonth() === dt.getMonth() &&
      df.getDate() === dt.getDate();
    if (sameDay) {
      return `${pad2(df.getMonth() + 1)}-${pad2(df.getDate())} ${pad2(df.getHours())}:${pad2(df.getMinutes())} ~ ${pad2(dt.getHours())}:${pad2(dt.getMinutes())}`;
    }
    return `${pad2(df.getMonth() + 1)}-${pad2(df.getDate())} ${pad2(df.getHours())}:${pad2(df.getMinutes())} ~ ${pad2(dt.getMonth() + 1)}-${pad2(dt.getDate())} ${pad2(dt.getHours())}:${pad2(dt.getMinutes())}`;
  }
  return `${range.fromExpr} ~ ${range.toExpr}`;
}

export interface TimeRangePickerProps {
  value: TimeRangeValue;
  onChange: (next: TimeRangeValue) => void;
  refreshSec?: number;
  onRefreshSecChange?: (sec: number) => void;
  onManualRefresh?: () => void;
  align?: 'left' | 'right';
  size?: 'sm' | 'xs';
  /** 紧凑触发器模式（隐藏外部 ‹ › 缩小 按钮，适合窄工具栏或移动端上下文栏） */
  compact?: boolean;
  /** 可选受控开关，允许外部触发器直接拉起时间范围选择面板/Sheet */
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  /** 移动端 Sheet 自定义标题 */
  sheetTitle?: string;
}

export const TimeRangePicker: React.FC<TimeRangePickerProps> = ({
  value,
  onChange,
  refreshSec,
  onRefreshSecChange,
  onManualRefresh,
  align = 'right',
  size = 'sm',
  compact = false,
  open: controlledOpen,
  onOpenChange,
  sheetTitle,
}) => {
  const isMobile = useIsMobile();
  const [internalOpen, setInternalOpen] = useState(false);
  const open = controlledOpen !== undefined ? controlledOpen : internalOpen;
  const setOpen = (next: boolean | ((prev: boolean) => boolean)) => {
    const resolved = typeof next === 'function' ? next(open) : next;
    if (onOpenChange) onOpenChange(resolved);
    else setInternalOpen(resolved);
  };

  const [refreshOpen, setRefreshOpen] = useState(false);
  const [draftFrom, setDraftFrom] = useState(value.fromExpr);
  const [draftTo, setDraftTo] = useState(value.toExpr);
  const [draftErr, setDraftErr] = useState('');
  const [presetQuery, setPresetQuery] = useState('');
  const [showAllMobilePresets, setShowAllMobilePresets] = useState(false);
  const [recents, setRecents] = useState<TimeRangeValue[]>([]);
  const [popoverShiftX, setPopoverShiftX] = useState(0);
  const [refreshAlign, setRefreshAlign] = useState<'left' | 'right'>('right');

  const wrapRef = useRef<HTMLDivElement>(null);
  const popoverRef = useRef<HTMLDivElement>(null);
  const refreshRef = useRef<HTMLDivElement>(null);
  const popoverOpenRef = useRef(false);
  popoverOpenRef.current = (!isMobile && open) || refreshOpen;

  useEffect(() => {
    setDraftFrom(value.fromExpr);
    setDraftTo(value.toExpr);
    setDraftErr('');
  }, [value.fromExpr, value.toExpr, open]);

  // 桌面端外部 pointerdown 与 Esc 关闭
  useEffect(() => {
    if (isMobile) return;
    const onDown = (e: PointerEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
      if (refreshRef.current && !refreshRef.current.contains(e.target as Node)) {
        setRefreshOpen(false);
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && popoverOpenRef.current) {
        // 先拦截 Escape 仅关闭时间下拉，避免同时触发外层全屏弹窗退出
        e.preventDefault();
        setOpen(false);
        setRefreshOpen(false);
      }
    };
    document.addEventListener('pointerdown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('pointerdown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [isMobile]);

  // 桌面端 Popover 视口边界防溢计算
  useLayoutEffect(() => {
    if (isMobile || !open) {
      setPopoverShiftX(0);
      return;
    }
    const pop = popoverRef.current;
    if (!pop || typeof window === 'undefined') return;
    const rect = pop.getBoundingClientRect();
    const vw = window.innerWidth;
    const margin = 8;
    let dx = 0;
    if (rect.right > vw - margin) {
      dx = vw - margin - rect.right;
    }
    if (rect.left + dx < margin) {
      dx += margin - (rect.left + dx);
    }
    setPopoverShiftX(Math.round(dx));
  }, [open, isMobile, align]);

  useLayoutEffect(() => {
    if (isMobile || !refreshOpen) {
      setRefreshAlign('right');
      return;
    }
    const wrap = refreshRef.current;
    if (!wrap || typeof window === 'undefined') return;
    const rect = wrap.getBoundingClientRect();
    setRefreshAlign(rect.right - 96 < 8 ? 'left' : 'right');
  }, [refreshOpen, isMobile]);

  const filteredPresets = useMemo(() => {
    const q = presetQuery.trim().toLowerCase();
    if (!q) return GRAFANA_PRESETS;
    return GRAFANA_PRESETS.filter(
      (p) =>
        p.label.toLowerCase().includes(q) ||
        p.fromExpr.toLowerCase().includes(q) ||
        (p.keywords && p.keywords.toLowerCase().includes(q))
    );
  }, [presetQuery]);

  const mobilePresets = useMemo(() => {
    if (showAllMobilePresets) return GRAFANA_PRESETS;
    return GRAFANA_PRESETS.filter((p) => MOBILE_PRIMARY_PRESET_KEYS.has(`${p.fromExpr}|${p.toExpr}`));
  }, [showAllMobilePresets]);

  const previewResolved = useMemo(() => {
    const now = Date.now();
    const f = parseGrafanaTimeExpr(draftFrom, now, false);
    const t = parseGrafanaTimeExpr(draftTo, now, false);
    return { f, t };
  }, [draftFrom, draftTo]);

  const pushRecent = (r: TimeRangeValue) => {
    setRecents((prev) => {
      const key = `${r.fromExpr}|${r.toExpr}`;
      const next = [r, ...prev.filter((x) => `${x.fromExpr}|${x.toExpr}` !== key)];
      return next.slice(0, 5);
    });
  };

  const applyDraft = () => {
    const now = Date.now();
    const f = parseGrafanaTimeExpr(draftFrom, now, false);
    const t = parseGrafanaTimeExpr(draftTo, now, false);
    if (!f) {
      setDraftErr('起始时间 (From) 格式无效，可使用 now-1h 或 YYYY-MM-DD HH:mm');
      return;
    }
    if (!t) {
      setDraftErr('结束时间 (To) 格式无效，可使用 now 或 YYYY-MM-DD HH:mm');
      return;
    }
    if (f >= t) {
      setDraftErr('起始时间必须早于结束时间');
      return;
    }
    if (t - f > 365 * 24 * 3600 * 1000) {
      setDraftErr('时间跨度不能超过 365 天');
      return;
    }
    setDraftErr('');
    const preset = GRAFANA_PRESETS.find((p) => p.fromExpr === draftFrom.trim() && p.toExpr === draftTo.trim());
    const next: TimeRangeValue = {
      fromExpr: draftFrom.trim(),
      toExpr: draftTo.trim(),
      label: preset?.label,
    };
    pushRecent(next);
    onChange(next);
    setOpen(false);
  };

  const stepShift = (dir: -1 | 1) => {
    const now = Date.now();
    const res = resolveTimeRange(value, now);
    const shift = Math.max(60_000, Math.round(res.spanMs * 0.5));
    let nextTo = res.toMs + dir * shift;
    let nextFrom = res.fromMs + dir * shift;
    if (dir === 1 && nextTo >= now - 10_000) {
      const spanMin = Math.max(1, Math.round(res.spanMs / 60_000));
      const expr = spanMin >= 1440 && spanMin % 1440 === 0
        ? `now-${spanMin / 1440}d`
        : spanMin >= 60 && spanMin % 60 === 0
          ? `now-${spanMin / 60}h`
          : `now-${spanMin}m`;
      const matched = GRAFANA_PRESETS.find((p) => p.fromExpr === expr && p.toExpr === 'now');
      onChange({ fromExpr: expr, toExpr: 'now', label: matched?.label });
      return;
    }
    if (nextTo > now) {
      const diff = nextTo - now;
      nextTo = now;
      nextFrom = Math.max(0, nextFrom - diff);
    }
    onChange({
      fromExpr: formatLocalDateTime(nextFrom),
      toExpr: formatLocalDateTime(nextTo),
    });
  };

  const zoomOut = () => {
    const now = Date.now();
    const res = resolveTimeRange(value, now);
    const half = Math.round(res.spanMs * 0.5);
    let nextFrom = res.fromMs - half;
    let nextTo = res.toMs + half;
    if (nextTo > now) {
      nextFrom -= nextTo - now;
      nextTo = now;
    }
    if (nextTo - nextFrom > 365 * 24 * 3600 * 1000) {
      nextFrom = nextTo - 365 * 24 * 3600 * 1000;
    }
    onChange({
      fromExpr: formatLocalDateTime(nextFrom),
      toExpr: nextTo >= now - 5000 ? 'now' : formatLocalDateTime(nextTo),
    });
  };

  const displayLabel = formatTimeRangeButtonLabel(value);
  const activeRefreshLabel = REFRESH_OPTIONS.find((r) => r.sec === refreshSec)?.label || (refreshSec ? `${refreshSec}s` : '关闭');
  const isXs = size === 'xs';
  const ctrlTextCls = isXs ? 'text-[11px]' : 'text-xs';
  const hideStepButtons = compact || isMobile;

  return (
    <div className={`inline-flex items-center gap-2 max-w-full ${ctrlTextCls}`}>
      {/* Liquid Glass 分段：PC 保持 后退 | 时间范围选择 | 前进 | 缩小；移动端自动收起外侧三钮进 Sheet */}
      <div ref={wrapRef} className="relative inline-flex items-center max-w-full">
        {hideStepButtons ? (
          <GlassButton
            size="sm"
            onClick={() => setOpen((v) => !v)}
            aria-expanded={open}
            icon={<Clock className="text-hm-accent" />}
            iconPosition="start"
            className={`max-w-full !px-3 ${open ? 'text-hm-accent' : ''}`}
          >
            <span className="inline-flex items-center gap-1.5 min-w-0">
              <span className="whitespace-nowrap font-medium tabular-nums truncate">{displayLabel}</span>
              {isMobile && onRefreshSecChange && (
                <span
                  className={`text-[10px] font-mono px-1.5 py-0.5 rounded-full shrink-0 tabular-nums ${
                    refreshSec
                      ? 'bg-hm-positive/16 text-hm-ok'
                      : 'bg-black/[0.06] text-[var(--hm-muted)] dark:bg-white/[0.10]'
                  }`}
                >
                  {activeRefreshLabel}
                </span>
              )}
              <ChevronDown
                className={`size-3.5 text-[var(--hm-muted)] shrink-0 transition-transform duration-150 ${
                  open ? 'rotate-180 text-hm-accent' : ''
                }`}
              />
            </span>
          </GlassButton>
        ) : (
          <GlassButtonGroup size="sm" material="clear" aria-label="时间范围控制" className="max-w-full">
            <GlassButtonGroupItem
              onClick={() => stepShift(-1)}
              title="向历史平移"
              aria-label="向历史平移"
              className="!px-0 w-7"
            >
              <ChevronLeft />
            </GlassButtonGroupItem>
            <GlassButtonGroupSeparator />
            <GlassButtonGroupItem
              onClick={() => setOpen((v) => !v)}
              aria-expanded={open}
              className={`${isXs ? '!px-2 text-[11.5px]' : '!px-2.5 text-xs'} min-w-0 max-w-[240px] ${
                open ? 'text-hm-accent' : ''
              }`}
            >
              <Clock className="text-hm-accent" />
              <span className="whitespace-nowrap font-medium tabular-nums truncate">{displayLabel}</span>
              <ChevronDown
                className={`text-[var(--hm-muted)] transition-transform duration-150 ${
                  open ? 'rotate-180 text-hm-accent' : ''
                }`}
              />
            </GlassButtonGroupItem>
            <GlassButtonGroupSeparator />
            <GlassButtonGroupItem
              onClick={() => stepShift(1)}
              title="向最新平移"
              aria-label="向最新平移"
              className="!px-0 w-7"
            >
              <ChevronRight />
            </GlassButtonGroupItem>
            <GlassButtonGroupSeparator />
            <GlassButtonGroupItem
              onClick={zoomOut}
              title="扩大 2 倍时间窗口"
              aria-label="扩大 2 倍时间窗口"
              className="!px-0 w-7"
            >
              <ZoomOut />
            </GlassButtonGroupItem>
          </GlassButtonGroup>
        )}

        {/* 桌面端（≥768px）：Apple Liquid Glass 磨砂圆角双栏 Popover + 视口边缘防溢 */}
        {!isMobile && open && (
          <div
            ref={popoverRef}
            style={popoverShiftX ? { transform: `translateX(${popoverShiftX}px)` } : undefined}
            className={`absolute top-full mt-2 z-50 w-[580px] max-w-[92vw] rounded-[24px] bg-white/95 dark:bg-[#181d2a]/95 border border-[var(--hm-border-strong)] backdrop-blur-sm shadow-[var(--hm-shadow-float)] hm-anim-dialog overflow-hidden grid grid-cols-1 sm:grid-cols-12 ${
              align === 'right' ? 'right-0' : 'left-0'
            }`}
          >
            {/* 左侧：绝对与相对表达式自定义 */}
            <div className="sm:col-span-6 p-4 border-b sm:border-b-0 sm:border-r border-[var(--hm-border)] space-y-3">
              <div className="text-xs font-semibold tracking-tight text-[var(--hm-text)] flex items-center gap-1.5">
                <Calendar className="w-3.5 h-3.5 text-hm-accent" />
                绝对与自定义时间范围
              </div>

              <div className="space-y-1">
                <div className="flex items-center justify-between text-[11px] text-[var(--hm-muted)]">
                  <label>起始时间 (From)</label>
                  <label className="text-[10.5px] font-medium text-hm-accent hover:underline cursor-pointer relative">
                    日历选择
                    <input
                      type="datetime-local"
                      value={previewResolved.f ? toDatetimeLocalInput(previewResolved.f) : ''}
                      onChange={(e) => {
                        if (e.target.value) setDraftFrom(e.target.value.replace('T', ' ') + ':00');
                      }}
                      className="absolute inset-0 opacity-0 cursor-pointer w-full h-full"
                    />
                  </label>
                </div>
                <input
                  value={draftFrom}
                  onChange={(e) => setDraftFrom(e.target.value)}
                  onKeyDown={(e) => e.key === 'Enter' && applyDraft()}
                  placeholder="now-1h 或 2026-11-30 00:00:00"
                  className="hm-input w-full h-9 px-3 font-mono text-xs tabular-nums"
                />
                {previewResolved.f && (
                  <div className="text-[10px] text-[var(--hm-muted)] font-mono tabular-nums px-0.5">
                    = {formatLocalDateTime(previewResolved.f)}
                  </div>
                )}
              </div>

              <div className="space-y-1">
                <div className="flex items-center justify-between text-[11px] text-[var(--hm-muted)]">
                  <label>结束时间 (To)</label>
                  <label className="text-[10.5px] font-medium text-hm-accent hover:underline cursor-pointer relative">
                    日历选择
                    <input
                      type="datetime-local"
                      value={previewResolved.t ? toDatetimeLocalInput(previewResolved.t) : ''}
                      onChange={(e) => {
                        if (e.target.value) setDraftTo(e.target.value.replace('T', ' ') + ':00');
                      }}
                      className="absolute inset-0 opacity-0 cursor-pointer w-full h-full"
                    />
                  </label>
                </div>
                <input
                  value={draftTo}
                  onChange={(e) => setDraftTo(e.target.value)}
                  onKeyDown={(e) => e.key === 'Enter' && applyDraft()}
                  placeholder="now 或 2026-11-30 01:00:00"
                  className="hm-input w-full h-9 px-3 font-mono text-xs tabular-nums"
                />
                {previewResolved.t && (
                  <div className="text-[10px] text-[var(--hm-muted)] font-mono tabular-nums px-0.5">
                    = {formatLocalDateTime(previewResolved.t)}
                  </div>
                )}
              </div>

              {draftErr && (
                <div className="px-3 py-2 rounded-[12px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-[11px] leading-snug">
                  {draftErr}
                </div>
              )}

              <div className="text-[10px] text-[var(--hm-muted)]">
                支持 <code className="font-mono">now-90m</code> / <code className="font-mono">now/d</code>
              </div>

              <div className="flex items-center justify-end gap-2 pt-0.5">
                <GlassButton size="sm" onClick={() => setOpen(false)} className="!px-3">
                  取消
                </GlassButton>
                <GlassButton
                  size="sm"
                  material="tinted"
                  onClick={applyDraft}
                  className="hm-primary !px-3.5"
                >
                  应用范围
                </GlassButton>
              </div>

              {recents.length > 0 && (
                <div className="pt-2.5 border-t border-[var(--hm-border)] space-y-1.5">
                  <div className="text-[10.5px] font-semibold text-[var(--hm-muted)]">最近使用</div>
                  <div className="space-y-1">
                    {recents.map((r, i) => (
                      <button
                        key={i}
                        type="button"
                        onClick={() => {
                          onChange(r);
                          setOpen(false);
                        }}
                        className="w-full text-left px-2.5 py-1 rounded-[10px] text-[11px] font-mono tabular-nums text-[var(--hm-text-secondary)] hover:bg-[var(--hm-surface-2)] hover:text-[var(--hm-text)] truncate transition"
                      >
                        {r.fromExpr} → {r.toExpr}
                      </button>
                    ))}
                  </div>
                </div>
              )}
            </div>

            {/* 右侧：快捷相对时间预设（清晰胶囊网格） */}
            <div className="sm:col-span-6 flex flex-col max-h-[360px] p-3.5 gap-2.5">
              <GlassInput
                size="sm"
                value={presetQuery}
                onValueChange={setPresetQuery}
                placeholder="搜索快捷区间..."
                start={<Search />}
                clearLabel="清除搜索"
                aria-label="搜索快捷区间"
                className="w-full"
              />
              <div className="flex-1 overflow-y-auto pr-0.5">
                {filteredPresets.length === 0 ? (
                  <div className="py-10 text-center text-xs text-[var(--hm-muted)]">
                    无匹配的快捷时间区间
                  </div>
                ) : (
                  <div className="grid grid-cols-2 gap-1.5">
                    {filteredPresets.map((p) => {
                      const active = value.fromExpr === p.fromExpr && value.toExpr === p.toExpr;
                      return (
                        <button
                          key={`${p.fromExpr}-${p.toExpr}`}
                          type="button"
                          title={`${p.label} (${p.fromExpr} → ${p.toExpr})`}
                          onClick={() => {
                            const next: TimeRangeValue = { fromExpr: p.fromExpr, toExpr: p.toExpr, label: p.label };
                            pushRecent(next);
                            onChange(next);
                            setOpen(false);
                          }}
                          className={`hm-pill-btn w-full py-2 px-2.5 text-[11.5px] tabular-nums justify-between ${
                            active ? 'hm-pill-btn-active' : ''
                          }`}
                        >
                          <span className="truncate">{p.label.replace(' (至今)', '')}</span>
                          <span className="text-[9.5px] font-mono opacity-60 shrink-0">{p.shortLabel}</span>
                        </button>
                      );
                    })}
                  </div>
                )}
              </div>
            </div>
          </div>
        )}
      </div>

      {/* 手动刷新 + 自动刷新频率选择器（移动端刷新间隔整合进 Sheet，仅保留手动刷新图标按钮） */}
      {(onManualRefresh || (!isMobile && onRefreshSecChange)) && (
        <div ref={refreshRef} className="relative inline-flex items-center">
          {onManualRefresh && !isMobile && onRefreshSecChange ? (
            <GlassButtonGroup size="sm" material="clear" aria-label="刷新与自动刷新">
              <GlassButtonGroupItem
                onClick={onManualRefresh}
                title="立即刷新"
                aria-label="立即刷新"
                className="!px-0 w-7"
              >
                <RefreshCw />
              </GlassButtonGroupItem>
              <GlassButtonGroupSeparator />
              <GlassButtonGroupItem
                onClick={() => setRefreshOpen((v) => !v)}
                aria-expanded={refreshOpen}
                title="自动刷新频率"
                className="!px-2.5 text-[11px] font-mono tabular-nums"
              >
                <span
                  className={
                    refreshSec
                      ? 'text-hm-ok font-semibold'
                      : 'text-[var(--hm-muted)]'
                  }
                >
                  {activeRefreshLabel}
                </span>
                <ChevronDown
                  className={`text-[var(--hm-muted)] transition-transform duration-150 ${
                    refreshOpen ? 'rotate-180' : ''
                  }`}
                />
              </GlassButtonGroupItem>
            </GlassButtonGroup>
          ) : onManualRefresh ? (
            <GlassButton
              size="sm"
              icon={<RefreshCw />}
              onClick={onManualRefresh}
              title="立即刷新"
              aria-label="立即刷新"
              className="w-8 !px-0"
            />
          ) : !isMobile && onRefreshSecChange ? (
            <GlassButton
              size="sm"
              onClick={() => setRefreshOpen((v) => !v)}
              aria-expanded={refreshOpen}
              title="自动刷新频率"
              icon={
                <ChevronDown
                  className={`transition-transform duration-150 ${refreshOpen ? 'rotate-180' : ''}`}
                />
              }
              className="!px-3 font-mono text-[11px] tabular-nums"
            >
              <span
                className={
                  refreshSec
                    ? 'text-hm-ok font-semibold'
                    : 'text-[var(--hm-muted)]'
                }
              >
                {activeRefreshLabel}
              </span>
            </GlassButton>
          ) : null}

          {!isMobile && onRefreshSecChange && refreshOpen && (
            <div
              className={`absolute top-full mt-2 z-50 w-28 rounded-[18px] bg-white/95 dark:bg-[#181d2a]/95 border border-[var(--hm-border-strong)] backdrop-blur-sm shadow-[var(--hm-shadow-float)] hm-anim-dialog p-1.5 space-y-0.5 ${
                refreshAlign === 'right' ? 'right-0' : 'left-0'
              }`}
            >
              {REFRESH_OPTIONS.map((opt) => (
                <button
                  key={opt.sec}
                  type="button"
                  onClick={() => {
                    onRefreshSecChange(opt.sec);
                    setRefreshOpen(false);
                  }}
                  className={`w-full px-2.5 py-1.5 rounded-[12px] text-left text-xs font-mono tabular-nums transition ${
                    refreshSec === opt.sec
                      ? 'bg-hm-accent/14 text-hm-accent font-semibold'
                      : 'text-[var(--hm-text-secondary)] hover:bg-[var(--hm-surface-2)] hover:text-[var(--hm-text)]'
                  }`}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          )}
        </div>
      )}

      {/* 移动端（<768px）：统一时间范围与自动刷新 Sheet */}
      {isMobile && (
        <Sheet
          open={open}
          onClose={() => setOpen(false)}
          variant="auto"
          desktop="none"
          title={sheetTitle || (onRefreshSecChange ? '时间范围与刷新' : '时间范围')}
          subtitle={displayLabel}
          footer={
            <GlassButton
              size="lg"
              material="tinted"
              onClick={() => setOpen(false)}
              className="w-full hm-primary"
            >
              完成
            </GlassButton>
          }
        >
          <div className="space-y-5">
            {/* 1. 3 列快捷时间胶囊网格 */}
            <div className="space-y-2">
              <div className="flex items-center justify-between">
                <span className="text-xs font-semibold text-[var(--hm-muted)]">快捷区间</span>
                <button
                  type="button"
                  onClick={() => setShowAllMobilePresets((v) => !v)}
                  className="text-xs font-medium text-hm-accent py-1 px-1"
                >
                  {showAllMobilePresets ? '收起' : `全部 (${GRAFANA_PRESETS.length})`}
                </button>
              </div>
              <div className="grid grid-cols-3 gap-2">
                {mobilePresets.map((p) => {
                  const active = value.fromExpr === p.fromExpr && value.toExpr === p.toExpr;
                  return (
                    <button
                      key={`${p.fromExpr}-${p.toExpr}`}
                      type="button"
                      onClick={() => {
                        const next: TimeRangeValue = { fromExpr: p.fromExpr, toExpr: p.toExpr, label: p.label };
                        pushRecent(next);
                        onChange(next);
                        setOpen(false);
                      }}
                      className={`hm-pill-btn min-h-[40px] px-2 text-xs tabular-nums ${
                        active ? 'hm-pill-btn-active' : ''
                      }`}
                    >
                      {p.label.replace(' (至今)', '')}
                    </button>
                  );
                })}
              </div>
            </div>

            {/* 2. 平移与缩小窗口 */}
            <div className="space-y-2">
              <div className="text-xs font-semibold text-[var(--hm-muted)]">窗口微调</div>
              <GlassButtonGroup size="md" material="clear" className="w-full" aria-label="窗口微调">
                <GlassButtonGroupItem onClick={() => stepShift(-1)} className="flex-1 text-xs">
                  <ChevronLeft /> 前移
                </GlassButtonGroupItem>
                <GlassButtonGroupSeparator />
                <GlassButtonGroupItem onClick={zoomOut} className="flex-1 text-xs">
                  <ZoomOut /> 缩小 2×
                </GlassButtonGroupItem>
                <GlassButtonGroupSeparator />
                <GlassButtonGroupItem onClick={() => stepShift(1)} className="flex-1 text-xs">
                  后移 <ChevronRight />
                </GlassButtonGroupItem>
              </GlassButtonGroup>
            </div>

            {/* 3. 自定义时间（原生 datetime-local，iOS 滚轮友好） */}
            <div className="space-y-2.5">
              <div className="text-xs font-semibold text-[var(--hm-muted)] flex items-center gap-1.5">
                <Calendar className="w-3.5 h-3.5 text-hm-accent" />
                自定义时间范围
              </div>
              <div className="space-y-2">
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">起始时间</label>
                  <input
                    type="datetime-local"
                    value={previewResolved.f ? toDatetimeLocalInput(previewResolved.f) : ''}
                    onChange={(e) => {
                      if (e.target.value) setDraftFrom(e.target.value.replace('T', ' ') + ':00');
                    }}
                    className="hm-input w-full h-11 px-3 text-base tabular-nums"
                  />
                </div>
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">结束时间</label>
                  <input
                    type="datetime-local"
                    value={previewResolved.t ? toDatetimeLocalInput(previewResolved.t) : ''}
                    onChange={(e) => {
                      if (e.target.value) setDraftTo(e.target.value.replace('T', ' ') + ':00');
                    }}
                    className="hm-input w-full h-11 px-3 text-base tabular-nums"
                  />
                </div>
              </div>
              {draftErr && (
                <div className="px-3 py-2 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs">
                  {draftErr}
                </div>
              )}
              <GlassButton
                size="md"
                onClick={applyDraft}
                className="w-full text-hm-accent dark:!text-hm-accent"
              >
                应用自定义时间
              </GlassButton>
            </div>

            {/* 4. 自动刷新间隔分段 */}
            {onRefreshSecChange && (
              <div className="space-y-2">
                <div className="text-xs font-semibold text-[var(--hm-muted)]">自动刷新</div>
                <SegmentedControl
                  fill
                  mono
                  size="md"
                  value={String(refreshSec ?? 0)}
                  onChange={(v) => onRefreshSecChange(Number(v))}
                  options={REFRESH_OPTIONS.map((opt) => ({
                    value: String(opt.sec),
                    label: opt.shortLabel,
                  }))}
                />
              </div>
            )}
          </div>
        </Sheet>
      )}
    </div>
  );
};
