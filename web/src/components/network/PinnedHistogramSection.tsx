import React, { useMemo, useState } from 'react';
import { Pin, X } from 'lucide-react';
import {
  LatencyHistogram,
  type HistogramCrossSourceBadge,
  type HistogramPinSnapshot,
  type HistogramTailMode,
} from '../LatencyHistogram';
import { type SmokePingLineItem } from '../SmokePingChart';
import { Checkbox } from '../ui/GlassControls';
import { StatusPill } from '../ui/GlassSurface';
import { SegmentedControl } from '../SegmentedControl';
import { useIsMobile } from '../../hooks/useMediaQuery';
import { type HistogramBucketMode, type HistogramClipRange } from '../../utils/latencyHistogram';
import {
  buildCrossSourceMeta,
  cleanTargetName,
  formatChartLineTitle,
  formatProtocolFamilyTag,
} from '../../utils/networkLabels';

export interface PinnedHistogramLineRef {
  dataKey: string;
  source_host_id: string;
  source_host_name: string;
  source_iata?: string;
  target_id: string;
  target_name: string;
  target_host_id?: string;
  target_iata?: string;
  protocol: string;
  family: string;
  route_mode: string;
  relay_host_id?: string;
  relay_host_name?: string;
}

export interface PinnedHistogramCard {
  pinKey: string;
  title: string;
  lines: PinnedHistogramLineRef[];
  bucketMode: HistogramBucketMode;
  tailMode: HistogramTailMode;
  manualClipRange?: HistogramClipRange | null;
  pinnedAt: number;
}

export interface PinnedHistogramSectionProps {
  cards: ReadonlyArray<PinnedHistogramCard>;
  getSamples: (line: PinnedHistogramLineRef) => any[];
  resolveSourceName?: (hostId: string, fallback: string) => string;
  resolveHostIATA?: (hostId?: string, fallback?: string) => string | undefined;
  rangeLabelText: string;
  loading?: boolean;
  /** 当前页面主直方图正在展示的组合键（仅 1 张且完全一致时折叠为提示条，避免同屏重复渲染） */
  activeSamePinKey?: string;
  /** 当前页面正在查看的活跃曲线，合并模式下可勾选一并叠加对比 */
  activeExtraLines?: ReadonlyArray<SmokePingLineItem>;
  activeExtraLabel?: string;
  emptySameHint?: string;
  onUnpinCard: (pinKey: string) => void;
  onUpdateCardSettings: (pinKey: string, snap: HistogramPinSnapshot) => void;
  onClearAll: () => void;
  /** 卡片表面材质（嵌套在趋势面板内时传入 subcard 以与烟雾/散点/直方图统一） */
  surface?: 'panel' | 'subcard';
  /** 悬停固定直方图线路时联动地图高亮 */
  onHoverLineKey?: (key: string | null) => void;
}

export const PinnedHistogramSection: React.FC<PinnedHistogramSectionProps> = ({
  cards,
  getSamples,
  resolveSourceName,
  resolveHostIATA,
  rangeLabelText,
  loading = false,
  activeSamePinKey,
  activeExtraLines = [],
  activeExtraLabel = '含当前查看线路',
  emptySameHint = '切换观测源、目标节点或调整选线后，这里将自动展开独立分卡与合并叠加对比。',
  onUnpinCard,
  onUpdateCardSettings,
  onClearAll,
  surface = 'panel',
  onHoverLineKey,
}) => {
  const isMobile = useIsMobile();
  const [viewMode, setViewMode] = useState<'split' | 'merge'>('split');
  const [cols, setCols] = useState<'1' | '2'>('1');
  const [includeActiveInMerge, setIncludeActiveInMerge] = useState(true);

  const srcNameOf = (hostId: string, fallback: string) =>
    resolveSourceName ? resolveSourceName(hostId, fallback) : fallback;

  const iataOf = (hostId?: string, fallback?: string) =>
    resolveHostIATA ? resolveHostIATA(hostId, fallback) : fallback;

  // 汇总全部涉及的源节点，用于跨源色标稳定着色
  const crossMeta = useMemo(() => {
    const ids: Array<string | undefined> = [];
    for (const c of cards) {
      for (const l of c.lines) ids.push(l.source_host_id);
    }
    for (const extra of activeExtraLines) {
      ids.push(extra.sourceHostId);
    }
    return buildCrossSourceMeta(ids);
  }, [cards, activeExtraLines]);

  const toSmokePingLine = (line: PinnedHistogramLineRef, crossMode: boolean): SmokePingLineItem => {
    const sName = srcNameOf(line.source_host_id, line.source_host_name);
    const sIata = iataOf(line.source_host_id, line.source_iata);
    const dIata = iataOf(line.target_host_id, line.target_iata);
    return {
      key: line.dataKey,
      label: formatChartLineTitle(sName, line.target_name),
      sourceHostId: line.source_host_id,
      sourceHostName: sName,
      sourceIATA: sIata,
      targetName: cleanTargetName(line.target_name),
      targetIATA: dIata,
      protocol: line.protocol || 'tcp',
      family: line.family || 'ipv4',
      routeMode: line.route_mode || 'direct',
      relayHostName: line.relay_host_name,
      pinned: true,
      crossSourceMode: crossMode,
      sourceAccentColor: crossMeta.colorBySourceId.get(line.source_host_id),
      samples: getSamples(line),
    };
  };

  // 计算「合并叠加」时的去重线路集合
  const { mergedLines, hasDistinctExtra } = useMemo(() => {
    const map = new Map<string, SmokePingLineItem>();
    for (const c of cards) {
      for (const l of c.lines) {
        if (!map.has(l.dataKey)) {
          map.set(l.dataKey, toSmokePingLine(l, crossMeta.isCrossSource));
        }
      }
    }
    let distinctExtra = false;
    for (const ex of activeExtraLines) {
      if (!map.has(ex.key)) {
        distinctExtra = true;
        if (includeActiveInMerge) {
          map.set(ex.key, {
            ...ex,
            crossSourceMode: crossMeta.isCrossSource,
            sourceAccentColor: ex.sourceHostId ? crossMeta.colorBySourceId.get(ex.sourceHostId) : ex.sourceAccentColor,
          });
        }
      }
    }
    return {
      mergedLines: Array.from(map.values()),
      hasDistinctExtra: distinctExtra,
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cards, activeExtraLines, includeActiveInMerge, crossMeta, getSamples]);

  if (cards.length === 0) return null;

  const onlySameAsActive =
    cards.length === 1 && Boolean(activeSamePinKey) && cards[0].pinKey === activeSamePinKey;

  const canMerge = cards.length >= 2 || mergedLines.length >= 2;
  const effectiveViewMode = canMerge ? viewMode : 'split';
  const showCrossLegend = crossMeta.isCrossSource;

  const sourceLegendEntries = Array.from(crossMeta.colorBySourceId.entries()).map(([sid, col]) => {
    let fallbackName = sid;
    let fallbackIata: string | undefined;
    for (const c of cards) {
      const hit = c.lines.find((l) => l.source_host_id === sid);
      if (hit) {
        fallbackName = hit.source_host_name;
        fallbackIata = hit.source_iata;
        break;
      }
    }
    if (fallbackName === sid) {
      const hitEx = activeExtraLines.find((x) => x.sourceHostId === sid);
      if (hitEx?.sourceHostName) fallbackName = hitEx.sourceHostName;
      if (hitEx?.sourceIATA) fallbackIata = hitEx.sourceIATA;
    }
    return {
      id: sid,
      name: srcNameOf(sid, fallbackName),
      iata: iataOf(sid, fallbackIata),
      color: col,
    };
  });

  return (
    <div className={`${surface === 'subcard' ? 'hm-chart-card' : 'hm-card'} p-3.5 sm:p-4 space-y-3 border-hm-accent/30`}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <span className="inline-flex items-center gap-1.5 text-sm font-semibold tracking-tight text-[var(--hm-text)]">
            <Pin className="w-3.5 h-3.5 text-hm-accent fill-current shrink-0" />
            <span>固定延迟直方图对比（{rangeLabelText}）</span>
          </span>

          <StatusPill tone="info" className="gap-1">
            <span>已固定 {cards.length} 张</span>
            <button
              type="button"
              onClick={onClearAll}
              className="ml-0.5 text-[var(--hm-muted)] hover:text-hm-error transition-colors cursor-pointer"
              title="清空全部固定直方图"
              aria-label="清空全部固定直方图"
            >
              <X className="w-3 h-3" />
            </button>
          </StatusPill>

          {showCrossLegend && (
            <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
              <span className="text-[var(--hm-muted)]">跨源:</span>
              {sourceLegendEntries.map((s) => (
                <span
                  key={s.id}
                  className="inline-flex items-center gap-1 h-5 px-2 rounded-full border text-[10.5px] font-medium whitespace-nowrap"
                  style={{ borderColor: `${s.color}55`, backgroundColor: `${s.color}14`, color: s.color }}
                >
                  <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ backgroundColor: s.color }} />
                  <span className="truncate max-w-[160px]">{s.name}</span>
                  {s.iata && <span className="font-mono text-[9.5px] opacity-80">{s.iata}</span>}
                </span>
              ))}
            </div>
          )}

          {loading && <StatusPill tone="info" dot pulse>同步中...</StatusPill>}
        </div>

        {!onlySameAsActive && (
          <div className="flex flex-wrap items-center gap-2 shrink-0">
            {effectiveViewMode === 'merge' && hasDistinctExtra && (
              <div className="inline-flex items-center [&_label_span]:text-[11.5px] [&_label_span]:font-medium [&_label_span]:text-[var(--hm-muted)] whitespace-nowrap">
                <Checkbox
                  size="sm"
                  checked={includeActiveInMerge}
                  onChange={setIncludeActiveInMerge}
                  label={activeExtraLabel}
                  aria-label={activeExtraLabel || '包含当前查看线路'}
                />
              </div>
            )}

            {canMerge && (
              <SegmentedControl
                size="xs"
                value={effectiveViewMode}
                onChange={setViewMode}
                options={[
                  { value: 'split', label: '分卡对照' },
                  { value: 'merge', label: '合并叠加' },
                ]}
              />
            )}

            {!isMobile && effectiveViewMode === 'split' && cards.length >= 2 && (
              <SegmentedControl
                size="xs"
                value={cols}
                onChange={setCols}
                options={[
                  { value: '1', label: '单列' },
                  { value: '2', label: '并排' },
                ]}
              />
            )}
          </div>
        )}
      </div>

      {onlySameAsActive ? (
        <div className="px-3.5 py-2.5 hm-card-subtle text-xs text-[var(--hm-muted)] flex flex-wrap items-center justify-between gap-2">
          <span>
            当前直方图 <b className="text-[var(--hm-text)]">{cards[0].title}</b> 已固定。{emptySameHint}
          </span>
        </div>
      ) : effectiveViewMode === 'merge' ? (
        <LatencyHistogram
          key={`merged-hist-${cards.map((c) => c.pinKey).join('_')}`}
          embedded
          lines={mergedLines}
          title={`合并对比（共 ${mergedLines.length} 条线路）`}
          onHoverLineKey={onHoverLineKey}
        />
      ) : (
        <div className={!isMobile && cols === '2' && cards.length >= 2 ? 'grid grid-cols-1 xl:grid-cols-2 gap-3' : 'space-y-3'}>
          {cards.map((card) => {
            const cardSourceIds = Array.from(new Set(card.lines.map((l) => l.source_host_id).filter(Boolean)));
            const primarySrcId = cardSourceIds[0];
            const accentColor =
              crossMeta.isCrossSource && primarySrcId
                ? crossMeta.colorBySourceId.get(primarySrcId)
                : undefined;

            const cardCrossBadges: HistogramCrossSourceBadge[] | undefined =
              crossMeta.isCrossSource
                ? cardSourceIds.map((sid) => {
                    const hit = card.lines.find((l) => l.source_host_id === sid)!;
                    return {
                      id: sid,
                      name: srcNameOf(sid, hit.source_host_name),
                      iata: iataOf(sid, hit.source_iata),
                      color: crossMeta.colorBySourceId.get(sid) || '#38bdf8',
                    };
                  })
                : undefined;

            const cardLines = card.lines.map((l) =>
              toSmokePingLine(l, crossMeta.isCrossSource || cardSourceIds.length > 1)
            );
            const singleLine = card.lines.length === 1 ? card.lines[0] : null;
            const singleDstIATA = singleLine ? iataOf(singleLine.target_host_id, singleLine.target_iata) : undefined;

            const headerBadges = singleLine ? (
              <div className="flex flex-wrap items-center gap-1.5">
                <StatusPill tone="info" className="text-[10px] font-mono px-2 py-0">
                  {formatProtocolFamilyTag(singleLine.protocol, singleLine.family)}
                </StatusPill>
                {singleLine.route_mode === 'relay' && (
                  <StatusPill tone="warn" className="text-[10px] px-2 py-0">
                    {singleLine.relay_host_name ? `via ${singleLine.relay_host_name}` : '中继'}
                  </StatusPill>
                )}
                {singleDstIATA && (
                  <StatusPill tone="neutral" className="text-[10px] font-mono px-2 py-0">
                    目标 · {singleDstIATA}
                  </StatusPill>
                )}
              </div>
            ) : (
              <StatusPill tone="neutral" className="text-[10px] font-mono px-2 py-0">
                {card.lines.length} 条曲线
              </StatusPill>
            );

            return (
              <LatencyHistogram
                key={card.pinKey}
                surface="subcard"
                lines={cardLines}
                title={card.title}
                pinned
                onTogglePin={() => onUnpinCard(card.pinKey)}
                initialBucketMode={card.bucketMode}
                initialTailMode={card.tailMode}
                initialManualClipRange={card.manualClipRange ?? null}
                onSettingsChange={(snap) => onUpdateCardSettings(card.pinKey, snap)}
                accentColor={accentColor}
                crossSourceBadges={cardCrossBadges}
                headerBadges={headerBadges}
                onHoverLineKey={onHoverLineKey}
              />
            );
          })}
        </div>
      )}
    </div>
  );
};
