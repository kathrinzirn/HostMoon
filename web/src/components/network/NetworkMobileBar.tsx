import React, { useEffect, useMemo, useState } from 'react';
import {
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Clock,
  RefreshCw,
  Search,
  SlidersHorizontal,
  ZoomOut,
} from 'lucide-react';
import {
  GlassButton,
  GlassButtonGroup,
  GlassButtonGroupItem,
  GlassButtonGroupSeparator,
  GlassInput,
} from '@/components/ui/GlassPrimitives';
import { Sheet } from '../ui/Sheet';
import { SegmentedControl } from '../SegmentedControl';
import {
  GRAFANA_PRESETS,
  TIME_RANGE_REFRESH_OPTIONS,
  TimeRangeValue,
  formatLocalDateTime,
  formatTimeRangeButtonLabel,
  resolveTimeRange,
  toDatetimeLocalInput,
} from '../TimeRangePicker';

export interface MobileHostOption {
  id: string;
  name: string;
  sublabel?: string;
  disabled?: boolean;
}

export interface NetworkMobileBarProps {
  hasChinaDock?: boolean;
  subTab: 'global' | 'china' | 'relay' | 'targets';
  // 源 / 起点节点选择
  srcHostId: string;
  onChangeSrcHostId: (id: string) => void;
  netHosts: MobileHostOption[];
  relaySourceHostId: string;
  onChangeRelaySourceHostId: (id: string) => void;
  agentHosts: MobileHostOption[];

  // 筛选维度
  chinaProto: 'tcp' | 'icmp';
  onChangeChinaProto: (p: 'tcp' | 'icmp') => void;
  chinaHasTCP: boolean;
  chinaHasICMP: boolean;
  proto: string;
  onChangeProto: (p: string) => void;
  family: string;
  onChangeFamily: (f: string) => void;
  metricStat: 'p50' | 'p95' | 'max';
  onChangeMetricStat: (m: 'p50' | 'p95' | 'max') => void;

  // 时间范围与自动刷新
  timeRange: TimeRangeValue;
  onChangeTimeRange: (next: TimeRangeValue) => void;
  refreshSec: number;
  onChangeRefreshSec: (sec: number) => void;
  onManualRefresh: () => void;
  refreshTick: number;
}

const MOBILE_TIME_PRESET_KEYS = [
  'now-1h|now',
  'now-6h|now',
  'now-12h|now',
  'now-24h|now',
  'now-7d|now',
  'now-30d|now',
  'now-15m|now',
  'now/d|now',
  'now-1d/d|now/d',
];

function shortTimeSummary(range: TimeRangeValue): string {
  const preset = GRAFANA_PRESETS.find((p) => p.fromExpr === range.fromExpr && p.toExpr === range.toExpr);
  if (preset?.shortLabel) {
    return preset.shortLabel.startsWith('今') || preset.shortLabel.startsWith('昨') || preset.shortLabel.startsWith('本')
      ? preset.shortLabel
      : `近${preset.shortLabel}`;
  }
  const full = formatTimeRangeButtonLabel(range);
  if (full.length <= 10) return full.replace(/\s+/g, '');
  return '自定义';
}

function shortProtoSummary(subTab: string, chinaProto: 'tcp' | 'icmp', proto: string): string {
  if (subTab === 'china') return chinaProto.toUpperCase();
  if (proto === 'tcp') return 'TCP';
  if (proto === 'tls') return 'TLS';
  if (proto === 'icmp') return 'ICMP';
  return '全部';
}

export const NetworkMobileBar: React.FC<NetworkMobileBarProps> = ({
  subTab, hasChinaDock,
  srcHostId,
  onChangeSrcHostId,
  netHosts,
  relaySourceHostId,
  onChangeRelaySourceHostId,
  agentHosts,
  chinaProto,
  onChangeChinaProto,
  chinaHasTCP,
  chinaHasICMP,
  proto,
  onChangeProto,
  family,
  onChangeFamily,
  metricStat,
  onChangeMetricStat,
  timeRange,
  onChangeTimeRange,
  refreshSec,
  onChangeRefreshSec,
  onManualRefresh,
  refreshTick,
}) => {
  const [sourceSheetOpen, setSourceSheetOpen] = useState(false);
  const [sourceQuery, setSourceQuery] = useState('');
  const [filterSheetOpen, setFilterSheetOpen] = useState(false);

  // 自定义时间草稿（原生 datetime-local）
  const [customFrom, setCustomFrom] = useState('');
  const [customTo, setCustomTo] = useState('');
  const [customErr, setCustomErr] = useState('');

  // 刷新按钮倒计时（仅相对时间 + 自动刷新开启时运行）
  const isRelative = useMemo(() => resolveTimeRange(timeRange).isRelative, [timeRange]);
  const [remainSec, setRemainSec] = useState<number>(refreshSec);

  useEffect(() => {
    if (!refreshSec || refreshSec <= 0 || !isRelative) {
      setRemainSec(0);
      return;
    }
    setRemainSec(refreshSec);
    const id = window.setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      setRemainSec((prev) => (prev <= 1 ? refreshSec : prev - 1));
    }, 1000);
    return () => window.clearInterval(id);
  }, [refreshSec, isRelative, refreshTick]);

  useEffect(() => {
    if (!filterSheetOpen) return;
    const win = resolveTimeRange(timeRange);
    setCustomFrom(toDatetimeLocalInput(win.fromMs));
    setCustomTo(toDatetimeLocalInput(win.toMs));
    setCustomErr('');
  }, [filterSheetOpen, timeRange]);

  const activeHosts = subTab === 'relay' ? agentHosts : netHosts;
  const activeHostId = subTab === 'relay' ? relaySourceHostId : srcHostId;
  const activeHost = useMemo(
    () => activeHosts.find((h) => h.id === activeHostId),
    [activeHosts, activeHostId]
  );

  const filteredHosts = useMemo(() => {
    const q = sourceQuery.trim().toLowerCase();
    if (!q) return activeHosts;
    return activeHosts.filter(
      (h) =>
        h.name.toLowerCase().includes(q) ||
        (h.sublabel || '').toLowerCase().includes(q)
    );
  }, [activeHosts, sourceQuery]);

  const mobilePresets = useMemo(
    () =>
      MOBILE_TIME_PRESET_KEYS.map((key) => {
        const [f, t] = key.split('|');
        return GRAFANA_PRESETS.find((p) => p.fromExpr === f && p.toExpr === t);
      }).filter((x): x is NonNullable<typeof x> => Boolean(x)),
    []
  );

  const shiftWindow = (dir: -1 | 1) => {
    const win = resolveTimeRange(timeRange);
    const half = Math.max(60_000, Math.round(win.spanMs / 2));
    const now = Date.now();
    let nextFrom = win.fromMs + dir * half;
    let nextTo = win.toMs + dir * half;
    if (nextTo > now) {
      nextTo = now;
      nextFrom = Math.max(0, now - win.spanMs);
    }
    onChangeTimeRange({
      fromExpr: formatLocalDateTime(nextFrom, true),
      toExpr: formatLocalDateTime(nextTo, true),
    });
  };

  const zoomOutWindow = () => {
    const win = resolveTimeRange(timeRange);
    const now = Date.now();
    const halfSpan = Math.max(60_000, Math.round(win.spanMs / 2));
    const nextFrom = Math.max(0, win.fromMs - halfSpan);
    const nextTo = Math.min(now, win.toMs + halfSpan);
    onChangeTimeRange({
      fromExpr: formatLocalDateTime(nextFrom, true),
      toExpr: formatLocalDateTime(nextTo, true),
    });
  };

  const applyCustomRange = () => {
    setCustomErr('');
    const f = Date.parse(customFrom);
    const t = Date.parse(customTo);
    if (!Number.isFinite(f) || !Number.isFinite(t)) {
      setCustomErr('请选择有效的起止时间');
      return;
    }
    if (f >= t) {
      setCustomErr('开始时间必须早于结束时间');
      return;
    }
    onChangeTimeRange({
      fromExpr: formatLocalDateTime(f, true),
      toExpr: formatLocalDateTime(t, true),
    });
  };

  const metricSummary = metricStat === 'p50' ? 'P50' : metricStat === 'max' ? 'MAX' : 'P95';
  const summaryText = subTab === 'global' ? shortTimeSummary(timeRange) : `${shortProtoSummary(subTab, chinaProto, proto)} · ${metricSummary} · ${shortTimeSummary(timeRange)}`;

  const showCountdown = refreshSec > 0 && isRelative;
  const ringProgress = showCountdown ? Math.max(0, Math.min(1, remainSec / refreshSec)) : 0;
  const ringCircumference = 2 * Math.PI * 10;

  const controls = (
    <div className="flex items-center gap-2 min-w-0">
      {subTab === 'relay' ? (
        <GlassButton
          size="sm"
          material="clear"
          onClick={() => {
            setSourceQuery('');
            setSourceSheetOpen(true);
          }}
          icon={<ChevronDown className="text-[var(--hm-muted)]" />}
          iconPosition="end"
          className="flex-1 min-w-0 justify-between !px-3 text-xs !font-medium [&>*]:min-w-0"
        >
          <span className="inline-flex items-center gap-1.5 min-w-0 truncate">
            <span className="text-[var(--hm-muted)] shrink-0">起点</span>
            <span className="font-semibold truncate">{activeHost?.name || '选择起点节点'}</span>
          </span>
        </GlassButton>
      ) : (
        <>
          {subTab !== 'global' && !hasChinaDock && <GlassButton
            size="sm"
            material="clear"
            onClick={() => {
              setSourceQuery('');
              setSourceSheetOpen(true);
            }}
            aria-label="切换观测源"
            icon={<ChevronDown className="text-[var(--hm-muted)]" />}
            iconPosition="end"
            className="max-w-[38%] min-w-0 shrink !px-2.5 text-xs !font-medium [&>*]:min-w-0"
          >
            <span className="truncate block">{activeHost?.name || '观测源'}</span>
          </GlassButton>}

          {/* 筛选与时间摘要 chip */}
          <GlassButton
            size="sm"
            material="clear"
            onClick={() => setFilterSheetOpen(true)}
            aria-label={subTab === 'global' ? '时间设置' : '筛选与时间设置'}
            icon={<SlidersHorizontal className="text-hm-accent" />}
            iconPosition="end"
            className="flex-1 min-w-0 justify-between !px-2.5 text-xs !font-medium [&>*]:min-w-0"
          >
            <span className="font-mono text-[11px] truncate block tabular-nums">{summaryText}</span>
          </GlassButton>

          {/* 手动刷新 + 倒计时环 */}
          <GlassButton
            size="sm"
            material="clear"
            onClick={onManualRefresh}
            aria-label="立即刷新数据"
            className={showCountdown ? '!px-2.5 gap-1' : 'w-8 !px-0'}
          >
            <span className="inline-flex items-center justify-center gap-1">
              <span className="relative w-5 h-5 inline-flex items-center justify-center shrink-0">
                {showCountdown && (
                  <svg
                    className="absolute inset-0 -rotate-90"
                    style={{ width: 20, height: 20 }}
                    viewBox="0 0 24 24"
                    aria-hidden="true"
                  >
                    <circle
                      cx="12"
                      cy="12"
                      r="10"
                      fill="none"
                      stroke="var(--hm-border-strong)"
                      strokeWidth="2"
                    />
                    <circle
                      cx="12"
                      cy="12"
                      r="10"
                      fill="none"
                      stroke="#007AFF"
                      strokeWidth="2"
                      strokeDasharray={ringCircumference}
                      strokeDashoffset={ringCircumference * (1 - ringProgress)}
                      strokeLinecap="round"
                    />
                  </svg>
                )}
                <RefreshCw
                  className="text-hm-accent"
                  style={{ width: 12, height: 12 }}
                />
              </span>
              {showCountdown && (
                <span
                  className="text-[10.5px] font-mono text-[var(--hm-muted)] tabular-nums text-right"
                  style={{ minWidth: `${String(refreshSec).length + 1}ch` }}
                >
                  {remainSec}s
                </span>
              )}
            </span>
          </GlassButton>
        </>
      )}
    </div>
  );

  return (
    <>
      {controls}

      {/* 观测源 / 起点节点选择 Sheet（可搜索，48px 行） */}
      <Sheet
        open={sourceSheetOpen}
        onClose={() => setSourceSheetOpen(false)}
        variant="auto"
        desktop="none"
        title={subTab === 'relay' ? '选择中继起点节点' : '选择观测源主机'}
      >
        <div className="space-y-3">
          {activeHosts.length > 5 && (
            <GlassInput
              size="md"
              value={sourceQuery}
              onValueChange={setSourceQuery}
              start={<Search className="text-[var(--hm-muted)]" />}
              placeholder="搜索节点名或区域..."
              clearLabel="清空"
              aria-label="搜索节点名或区域"
              className="w-full"
            />
          )}

          <div className="divide-y divide-[var(--hm-border)] rounded-[14px] border border-[var(--hm-border)] overflow-hidden bg-[var(--hm-surface-2)]">
            {filteredHosts.length === 0 ? (
              <div className="py-8 text-center text-xs text-[var(--hm-muted)]">无匹配节点</div>
            ) : (
              filteredHosts.map((h) => {
                const selected = h.id === activeHostId;
                return (
                  <button
                    key={h.id}
                    disabled={h.disabled}
                    type="button"
                    onClick={() => {
                      if (subTab === 'relay') onChangeRelaySourceHostId(h.id);
                      else onChangeSrcHostId(h.id);
                      setSourceSheetOpen(false);
                    }}
                    className={`disabled:cursor-not-allowed disabled:opacity-40 w-full min-h-[48px] px-3.5 py-2.5 flex items-center justify-between gap-2 text-left transition-colors ${
                      selected
                        ? 'bg-hm-accent/12 text-hm-accent'
                        : 'text-[var(--hm-text)] active:bg-[var(--hm-surface-3)]'
                    }`}
                  >
                    <div className="min-w-0 flex-1">
                      <div className="text-sm font-medium truncate">{h.name}</div>
                      {h.sublabel && (
                        <div className="text-[11px] font-mono text-[var(--hm-muted)] mt-0.5">
                          {h.sublabel}
                        </div>
                      )}
                    </div>
                    {selected && <Check className="w-4 h-4 text-hm-accent shrink-0" />}
                  </button>
                );
              })
            )}
          </div>
        </div>
      </Sheet>

      {/* 筛选与时间 Sheet（实时生效 + 吸底完成按钮） */}
      <Sheet
        open={filterSheetOpen}
        onClose={() => setFilterSheetOpen(false)}
        variant="auto"
        desktop="none"
        title={subTab === 'global' ? '时间设置' : '筛选与时间'}
        subtitle={formatTimeRangeButtonLabel(timeRange)}
        footer={
          <GlassButton
            size="lg"
            material="tinted"
            onClick={() => setFilterSheetOpen(false)}
            className="w-full hm-primary"
          >
            完成
          </GlassButton>
        }
      >
        <div className="space-y-4 text-xs">
          {subTab !== 'global' && <>
          {/* 1. 协议（中国四网关闭 ICMP 全局开关时隐藏协议切换） */}
          {(subTab !== 'china' || chinaHasICMP) && (
            <div className="space-y-1.5">
              <div className="text-[11px] font-medium text-[var(--hm-muted)]">探测协议</div>
              {subTab === 'china' ? (
                <SegmentedControl
                  fill
                  size="sm"
                  mono
                  value={chinaProto}
                  onChange={(v) => onChangeChinaProto(v as 'tcp' | 'icmp')}
                  options={[
                    { value: 'tcp', label: 'TCP', disabled: !chinaHasTCP && chinaHasICMP },
                    { value: 'icmp', label: 'ICMP', disabled: !chinaHasICMP && chinaHasTCP },
                  ]}
                />
              ) : (
                <SegmentedControl
                  fill
                  size="sm"
                  value={proto}
                  onChange={onChangeProto}
                  options={[
                    { value: 'tcp', label: 'TCPing' },
                    { value: '', label: '全部' },
                    { value: 'tls', label: 'TLS' },
                    { value: 'icmp', label: 'ICMP' },
                  ]}
                />
              )}
            </div>
          )}

          {/* 3. 地址族（非四网） */}
          {subTab !== 'china' && (
            <div className="space-y-1.5">
              <div className="text-[11px] font-medium text-[var(--hm-muted)]">地址族</div>
              <SegmentedControl
                fill
                size="sm"
                value={family}
                onChange={onChangeFamily}
                options={[
                  { value: '', label: 'IPv4 + IPv6' },
                  { value: 'ipv4', label: '仅 IPv4' },
                  { value: 'ipv6', label: '仅 IPv6' },
                ]}
              />
            </div>
          )}

          {/* 4. 统计口径 */}
          <div className="space-y-1.5">
            <div className="text-[11px] font-medium text-[var(--hm-muted)]">延迟统计口径</div>
            <SegmentedControl
              fill
              size="sm"
              mono
              value={metricStat}
              onChange={(v) => onChangeMetricStat(v as 'p50' | 'p95' | 'max')}
              options={[
                { value: 'p50', label: 'P50 中位' },
                { value: 'p95', label: 'P95' },
                { value: 'max', label: 'MAX 峰值' },
              ]}
            />
          </div>

          </>}
          {/* 5. 时间范围：3 列快捷芯片 + 平移缩小 + 原生 datetime-local */}
          <div className="space-y-2 pt-1 border-t border-[var(--hm-border)]">
            <div className="flex items-center justify-between">
              <span className="text-[11px] font-medium text-[var(--hm-muted)] inline-flex items-center gap-1">
                <Clock className="w-3.5 h-3.5 text-hm-accent" /> 时间范围
              </span>
              <span className="text-[11px] font-mono text-[var(--hm-muted)] tabular-nums">
                {formatTimeRangeButtonLabel(timeRange)}
              </span>
            </div>

            <div className="grid grid-cols-3 gap-2">
              {mobilePresets.map((p) => {
                const active = timeRange.fromExpr === p.fromExpr && timeRange.toExpr === p.toExpr;
                return (
                  <button
                    key={`${p.fromExpr}|${p.toExpr}`}
                    type="button"
                    onClick={() =>
                      onChangeTimeRange({
                        fromExpr: p.fromExpr,
                        toExpr: p.toExpr,
                        label: p.label,
                      })
                    }
                    className={`hm-pill-btn h-9 px-2 text-xs ${
                      active ? 'hm-pill-btn-active' : ''
                    }`}
                  >
                    {p.label.replace(' (至今)', '')}
                  </button>
                );
              })}
            </div>

            {/* 平移与缩小 */}
            <GlassButtonGroup
              size="sm"
              material="clear"
              aria-label="平移与缩放时间窗口"
              className="w-full"
            >
              <GlassButtonGroupItem onClick={() => shiftWindow(-1)} className="flex-1 text-xs">
                <ChevronLeft /> 前移
              </GlassButtonGroupItem>
              <GlassButtonGroupSeparator />
              <GlassButtonGroupItem onClick={zoomOutWindow} className="flex-1 text-xs">
                <ZoomOut /> 缩小
              </GlassButtonGroupItem>
              <GlassButtonGroupSeparator />
              <GlassButtonGroupItem onClick={() => shiftWindow(1)} className="flex-1 text-xs">
                后移 <ChevronRight />
              </GlassButtonGroupItem>
            </GlassButtonGroup>

            {/* 自定义绝对时间（原生 datetime-local） */}
            <div className="hm-card-subtle p-3 space-y-2.5">
              <div className="text-[11px] font-medium text-[var(--hm-muted)]">自定义起止时间</div>
              <div className="space-y-2">
                <label className="block space-y-1">
                  <span className="text-[10.5px] text-[var(--hm-muted)]">开始时间</span>
                  <input
                    type="datetime-local"
                    value={customFrom}
                    onChange={(e) => setCustomFrom(e.target.value)}
                    className="hm-input w-full h-10 px-3 font-mono text-xs"
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-[10.5px] text-[var(--hm-muted)]">结束时间</span>
                  <input
                    type="datetime-local"
                    value={customTo}
                    onChange={(e) => setCustomTo(e.target.value)}
                    className="hm-input w-full h-10 px-3 font-mono text-xs"
                  />
                </label>
              </div>
              {customErr && <div className="text-[11px] text-hm-error">{customErr}</div>}
              <GlassButton
                size="sm"
                material="tinted"
                onClick={applyCustomRange}
                className="w-full hm-primary"
              >
                应用自定义区间
              </GlassButton>
            </div>
          </div>

          {/* 6. 自动刷新间隔 */}
          <div className="space-y-1.5 pt-1 border-t border-[var(--hm-border)]">
            <div className="text-[11px] font-medium text-[var(--hm-muted)]">自动刷新频率</div>
            <SegmentedControl
              fill
              scrollable
              size="sm"
              mono
              value={String(refreshSec)}
              onChange={(v) => onChangeRefreshSec(Number(v))}
              options={TIME_RANGE_REFRESH_OPTIONS.map((o) => ({
                value: String(o.sec),
                label: o.shortLabel,
              }))}
            />
          </div>
        </div>
      </Sheet>
    </>
  );
};
