import React, { useCallback, useDeferredValue, useEffect, useMemo, useState } from 'react';
import { MoreHorizontal, SlidersHorizontal } from 'lucide-react';
import { GlassButton, useIsDarkTheme } from '@/components/ui/GlassPrimitives';
import { escapeHtml, isProbeTimeout } from '../api';
import { EChart } from './EChart';
import {
  PeakClipSlider,
  buildIncidentAnnotationSeries,
  computePeakClipCap,
  baselineAxisGutter,
  type ChartIncidentAnnotation,
  type SmokePingLineItem,
} from './SmokePingChart';
import { healthStateColor, healthStateMeta } from '../utils/linkHealth';
import {
  CompactChartLegend,
  type CompactChartLegendEntry,
} from './network/CompactChartLegend';
import { RangeSlider } from './ui/GlassControls';
import { StatusPill } from './ui/GlassSurface';
import { Sheet } from './ui/Sheet';
import { useIsMobile } from '../hooks/useMediaQuery';
import type { EChartsCoreOption } from '../utils/echartsCore';
import {
  buildLossDepthRamp,
  darkenColorForLoss,
  getLossDepthTier,
  lossDepthStrokeWidth,
  OVERLAY_LOSS_TIER_LABELS,
} from '../utils/networkColors';
import { buildCompactLegendItems } from '../utils/networkLabels';

function fmtOverlayClock(d: Date, withSeconds: boolean): string {
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  if (!withSeconds) return `${hh}:${mm}`;
  return `${hh}:${mm}:${String(d.getSeconds()).padStart(2, '0')}`;
}

export const OVERLAY_DARK_PALETTE = [
  '#38bdf8',
  '#34d399',
  '#a78bfa',
  '#fbbf24',
  '#fb7185',
  '#2dd4bf',
  '#60a5fa',
  '#f472b6',
  '#f97316',
  '#a3e635',
  '#e879f9',
  '#22d3ee',
  '#facc15',
  '#818cf8',
  '#4ade80',
  '#f87171',
] as const;

export const OVERLAY_LIGHT_PALETTE = [
  '#007AFF',
  '#059669',
  '#7c3aed',
  '#d97706',
  '#e11d48',
  '#0d9488',
  '#2563eb',
  '#db2777',
  '#ea580c',
  '#65a30d',
  '#c026d3',
  '#0891b2',
  '#ca8a04',
  '#4f46e5',
  '#16a34a',
  '#dc2626',
] as const;

function pickSampleP50(s: any): number {
  const p50 = Number(s?.p50_ms ?? 0);
  if (Number.isFinite(p50) && p50 > 0) return p50;
  const mean = Number(s?.mean_ms ?? 0);
  if (Number.isFinite(mean) && mean > 0) return mean;
  return Number(s?.p95_ms ?? 0);
}

export interface BuildOverlayChartParams {
  lines: SmokePingLineItem[];
  hiddenKeys: ReadonlySet<string>;
  fromMs: number;
  toMs: number;
  metricStat: 'p50' | 'p95' | 'max';
  peakClip: number;
  isMobile: boolean;
  isLightTheme: boolean;
  /** 可选：后端权威异常区段（同时自动收集可见 line.incidents 并聚类去重，无异常零开销） */
  incidents?: ReadonlyArray<ChartIncidentAnnotation>;
  /** 可选：后端 24h 去污染稳健基线 P50（ms，仅显式传入或单条可见线携带时绘制，不画 ±3·MAD 带以免糊） */
  baselineP50Ms?: number;
}

export interface BuiltOverlayChart {
  option: EChartsCoreOption;
  clipInfo: ReturnType<typeof computePeakClipCap>;
  legendEntries: CompactChartLegendEntry[];
  hasAnyLoss: boolean;
  lossDepthRamp: string[];
  baselineP50Ms?: number;
}

/**
 * 构建纯折线多路同屏叠加对比图配置（隐藏烟雾、每条线路自动分配高区分度颜色、
 * 同色加深体现该时点丢包、支持已固定/跨源线路、半透明紧凑毛玻璃自适应 Tooltip）。
 */
export function buildMultiLineOverlayChart({
  lines,
  hiddenKeys,
  fromMs,
  toMs,
  metricStat,
  peakClip,
  isMobile,
  isLightTheme,
  incidents,
  baselineP50Ms,
}: BuildOverlayChartParams): BuiltOverlayChart {
  const palette = isLightTheme ? OVERLAY_LIGHT_PALETTE : OVERLAY_DARK_PALETTE;
  const spanMs = Math.max(1000, toMs - fromMs);
  const compactMeta = buildCompactLegendItems(
    lines.map((l) => ({
      key: l.key,
      label: l.label,
      sourceHostId: l.sourceHostId,
      sourceHostName: l.sourceHostName,
      targetName: l.targetName,
      protocol: l.protocol,
      family: l.family,
      routeMode: l.routeMode,
      relayHostName: l.relayHostName,
      pinned: l.pinned,
    }))
  );

  const allVals: number[] = [];
  for (const line of lines) {
    if (hiddenKeys.has(line.key)) continue;
    for (const s of line.samples || []) {
      const p50 = pickSampleP50(s);
      const rawVal =
        metricStat === 'p50'
          ? p50
          : metricStat === 'max'
            ? s.max_ms > 0
              ? s.max_ms
              : s.p95_ms
            : s.p95_ms > 0
              ? s.p95_ms
              : p50;
      if (!isProbeTimeout(rawVal, s.loss_pct, s.status_code) && rawVal > 0) {
        allVals.push(rawVal);
      }
    }
  }
  const clipInfo = computePeakClipCap(allVals, peakClip);
  const cap = clipInfo.capMs;
  const rawLookup = new Map<string, number>();
  const lossLookup = new Map<string, { lossPct: number; sent: number; ok: number }>();
  const baseColorBySeries = new Map<string, string>();
  const fullLabelBySeries = new Map<string, string>();
  const pinnedBySeries = new Map<string, boolean>();
  const suppressedBySeries = new Map<string, boolean>();
  const suppressedLineKeys = new Set<string>();

  const legendEntries: CompactChartLegendEntry[] = lines.map((line, idx) => {
    const meta = compactMeta[idx];
    const color = palette[idx % palette.length];
    baseColorBySeries.set(meta.seriesName, color);
    fullLabelBySeries.set(meta.seriesName, meta.fullLabel);
    pinnedBySeries.set(meta.seriesName, Boolean(line.pinned));
    const isSup = Boolean(line.suppressAlertVisual);
    suppressedBySeries.set(meta.seriesName, isSup);
    if (isSup) suppressedLineKeys.add(line.key);
    return {
      key: line.key,
      shortLabel: meta.shortLabel,
      fullLabel: meta.fullLabel,
      color,
      tag: meta.tag,
      pinned: Boolean(line.pinned),
      hidden: hiddenKeys.has(line.key),
      onUnpin: line.pinned && line.onTogglePin ? line.onTogglePin : undefined,
      onRemove: line.onRemove,
    };
  });

  const baseLineSeries: any[] = [];
  const lossOverlaySeries: any[] = [];
  let hasAnyLoss = false;

  lines.forEach((line, idx) => {
    const meta = compactMeta[idx];
    const baseColor = palette[idx % palette.length];
    const ramp = buildLossDepthRamp(baseColor, isLightTheme);
    const isHidden = hiddenKeys.has(line.key);

    const sorted = (line.samples || []).slice().sort((a: any, b: any) => a.ts_ms - b.ts_ms);

    const diffs: number[] = [];
    for (let i = 1; i < sorted.length; i++) {
      const d = sorted[i].ts_ms - sorted[i - 1].ts_ms;
      if (d > 0) diffs.push(d);
    }
    diffs.sort((a, b) => a - b);
    const medianStep = diffs.length > 0 ? diffs[Math.floor(diffs.length / 2)] : 60_000;
    const maxGapMs = Math.max(medianStep * 4.5, 180_000);

    const pts: Array<[number, number | null]> = [];
    // [prevTs, prevVal, curTs, curVal, tier, kind]  kind: 0=连线丢包段, 1=孤立丢包点, 2=100%全丢断点标
    const lossSegs: Array<[number, number, number, number, number, number]> = [];
    let prevValidTs: number | null = null;
    let prevValidVal: number | null = null;

    for (let i = 0; i < sorted.length; i++) {
      const s = sorted[i];
      const p50 = pickSampleP50(s);
      const rawVal =
        metricStat === 'p50'
          ? p50
          : metricStat === 'max'
            ? s.max_ms > 0
              ? s.max_ms
              : s.p95_ms
            : s.p95_ms > 0
              ? s.p95_ms
              : p50;
      const unavail = s.status_code === 'icmp_unavailable';
      const bad = isProbeTimeout(rawVal, s.loss_pct, s.status_code);
      const rawLoss = unavail ? 0 : Math.max(0, Math.min(100, Number(s.loss_pct || 0)));
      const effLoss = !unavail && bad && rawLoss <= 0 ? 100 : rawLoss;

      if (prevValidTs !== null && s.ts_ms - prevValidTs > maxGapMs) {
        pts.push([prevValidTs + 1, null]);
      }

      if (!bad && rawVal > 0) {
        rawLookup.set(`${meta.seriesName}|${s.ts_ms}`, Number(rawVal.toFixed(1)));
      }
      if (effLoss > 0) {
        lossLookup.set(`${meta.seriesName}|${s.ts_ms}`, {
          lossPct: effLoss,
          sent: Number(s.sent_count || 0),
          ok: Number(s.success_count || 0),
        });
        if (!isHidden) hasAnyLoss = true;
      }

      const clamped = cap !== null && rawVal > cap ? cap : rawVal;
      const val = bad ? null : Number((clamped || 0).toFixed(2));
      pts.push([s.ts_ms, val]);

      const tier = getLossDepthTier(effLoss);
      if (!isHidden && tier > 0) {
        if (val !== null) {
          if (prevValidTs !== null && prevValidVal !== null && s.ts_ms - prevValidTs <= maxGapMs) {
            lossSegs.push([prevValidTs, prevValidVal, s.ts_ms, val, tier, 0]);
          } else {
            lossSegs.push([s.ts_ms, val, s.ts_ms, val, tier, 1]);
          }
        } else {
          lossSegs.push([s.ts_ms, prevValidVal ?? -1, s.ts_ms, -1, 4, 2]);
        }
      }

      if (val !== null) {
        prevValidTs = s.ts_ms;
        prevValidVal = val;
      }
    }

    baseLineSeries.push({
      id: `overlay_line_${idx}`,
      name: meta.seriesName,
      type: 'line',
      smooth: false,
      showSymbol: false,
      symbol: 'circle',
      symbolSize: 5,
      connectNulls: false,
      sampling: 'lttb',
      animationDurationUpdate: 0,
      emphasis: {
        focus: 'series',
        lineStyle: { width: 2.3, opacity: 1 },
      },
      blur: {
        lineStyle: { opacity: isLightTheme ? 0.22 : 0.18 },
      },
      lineStyle: {
        width: isLightTheme ? 1.6 : 1.5,
        opacity: isLightTheme ? 0.92 : 0.88,
      },
      itemStyle: { color: baseColor },
      data: pts,
    });

    if (lossSegs.length > 0) {
      lossOverlaySeries.push({
        id: `overlay_loss_${idx}`,
        type: 'custom',
        silent: true,
        legendHoverLink: false,
        tooltip: { show: false },
        clip: true,
        z: 5 + idx,
        encode: { x: 2, y: -1 },
        data: lossSegs,
        renderItem: (params: any, api: any) => {
          const pTs = api.value(0);
          const pVal = api.value(1);
          const cTs = api.value(2);
          const cVal = api.value(3);
          const tier = Math.max(1, Math.min(4, Number(api.value(4) || 1))) as 1 | 2 | 3 | 4;
          const kind = api.value(5);
          const coordSys = params.coordSys;
          if (!coordSys) return null;

          const color = ramp[tier];
          const strokeW = lossDepthStrokeWidth(tier);
          const glowStyle = !isLightTheme && tier >= 2 ? { shadowColor: baseColor, shadowBlur: 4 } : {};

          if (kind === 2) {
            const cx = api.coord([cTs, 0])[0];
            const bottomY = coordSys.y + coordSys.height;
            const children: any[] = [
              {
                type: 'rect',
                shape: { x: cx - 1.5, y: bottomY - 9, width: 3, height: 9, r: 1 },
                style: { fill: color, ...glowStyle },
              },
            ];
            if (typeof pVal === 'number' && pVal > 0) {
              const cy = api.coord([cTs, pVal])[1];
              if (cy >= coordSys.y && cy <= bottomY) {
                children.push({
                  type: 'circle',
                  shape: { cx, cy, r: 3 },
                  style: {
                    fill: isLightTheme ? '#ffffff' : '#0f172a',
                    stroke: color,
                    lineWidth: 2,
                    ...glowStyle,
                  },
                });
              }
            }
            return { type: 'group', children };
          }

          const pt2 = api.coord([cTs, cVal]);
          if (kind === 1) {
            return {
              type: 'circle',
              shape: { cx: pt2[0], cy: pt2[1], r: 2.2 + tier * 0.32 },
              style: { fill: color, ...glowStyle },
            };
          }

          const pt1 = api.coord([pTs, pVal]);
          const children: any[] = [
            {
              type: 'line',
              shape: { x1: pt1[0], y1: pt1[1], x2: pt2[0], y2: pt2[1] },
              style: {
                stroke: color,
                lineWidth: strokeW,
                lineCap: 'round',
                ...glowStyle,
              },
            },
          ];

          if (tier >= 2 || Math.abs(pt2[0] - pt1[0]) < 2.2) {
            children.push({
              type: 'circle',
              shape: { cx: pt2[0], cy: pt2[1], r: tier >= 3 ? 2.6 : 1.9 },
              style: { fill: color, ...glowStyle },
            });
          }

          return { type: 'group', children };
        },
      });
    }
  });

  // 收集当前可见线路的后端权威异常区段与外部传入异常（无异常时零渲染开销）
  const collectedIncidents: ChartIncidentAnnotation[] = [];
  if (Array.isArray(incidents) && incidents.length > 0) {
    for (const inc of incidents) {
      if (inc.lineKey && (hiddenKeys.has(inc.lineKey) || suppressedLineKeys.has(inc.lineKey))) continue;
      collectedIncidents.push(inc);
    }
  }
  const visibleLines: SmokePingLineItem[] = [];
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (hiddenKeys.has(line.key)) continue;
    visibleLines.push(line);
    if (!line.suppressAlertVisual && Array.isArray(line.incidents) && line.incidents.length > 0) {
      const label = compactMeta[i]?.shortLabel || line.label;
      for (const inc of line.incidents) {
        collectedIncidents.push({
          ...inc,
          lineKey: line.key,
          lineLabel: label,
        });
      }
    }
  }
  const resolvedBaselineP50Ms =
    baselineP50Ms && baselineP50Ms > 0
      ? baselineP50Ms
      : visibleLines.length === 1 &&
          visibleLines[0].baselineP50Ms &&
          visibleLines[0].baselineP50Ms > 0
        ? visibleLines[0].baselineP50Ms
        : undefined;

  const incidentOverlay = buildIncidentAnnotationSeries({
    incidents: collectedIncidents,
    baselineP50Ms: resolvedBaselineP50Ms,
    showBaselineBand: false,
    xAxisMin: fromMs,
    xAxisMax: toMs,
    spanMs,
    cap,
    light: isLightTheme,
    mergeOverlapping: true,
  });
  const hasIncidentVisual = incidentOverlay.visibleSpans.length > 0;

  const series = [
    ...(incidentOverlay.backdropSeries ? [incidentOverlay.backdropSeries] : []),
    ...baseLineSeries,
    ...lossOverlaySeries,
    ...(incidentOverlay.topBarSeries ? [incidentOverlay.topBarSeries] : []),
  ];
  const firstVisibleIdx = lines.findIndex((l) => !hiddenKeys.has(l.key));
  const legendSwatchBase = palette[(firstVisibleIdx >= 0 ? firstVisibleIdx : 0) % palette.length];
  const lossDepthRamp = buildLossDepthRamp(legendSwatchBase, isLightTheme);

  const axisColor = isLightTheme ? '#64748b' : '#94a3b8';
  const splitLineColor = isLightTheme ? 'rgba(15,23,42,0.065)' : 'rgba(148,163,184,0.085)';
  const metricTag = metricStat.toUpperCase();

  const option: EChartsCoreOption = {
    backgroundColor: 'transparent',
    animation: false,
    animationDurationUpdate: 0,
    tooltip: {
      trigger: 'axis',
      confine: true,
      backgroundColor: isLightTheme ? 'rgba(255, 255, 255, 0.95)' : 'rgba(15, 20, 32, 0.94)',
      borderColor: isLightTheme ? 'rgba(15, 23, 42, 0.12)' : 'rgba(255, 255, 255, 0.14)',
      borderWidth: 1,
      padding: [6, 9],
      extraCssText: isLightTheme
        ? 'border-radius:11px;box-shadow:0 6px 18px -6px rgba(15,23,42,0.14),0 1px 2px rgba(15,23,42,0.06);pointer-events:none;max-width:290px;'
        : 'border-radius:11px;box-shadow:0 8px 22px -6px rgba(0,0,0,0.48),0 1px 2px rgba(0,0,0,0.28);pointer-events:none;max-width:290px;',
      textStyle: {
        color: isLightTheme ? '#0f172a' : '#f1f5f9',
        fontSize: 10.5,
      },
      axisPointer: {
        type: 'line',
        lineStyle: {
          color: isLightTheme ? 'rgba(0,122,255,0.35)' : 'rgba(10,132,255,0.42)',
          width: 1,
          type: 'dashed',
        },
      },
      formatter: (params: any) => {
        const arr = (Array.isArray(params) ? params : [params]).filter(
          (it: any) => it?.seriesType === 'line' && it?.seriesId !== 'hm_incident_backdrop'
        );
        const ts = arr[0]?.value?.[0];
        if (typeof ts !== 'number') return '';
        const d = new Date(ts);
        const timeStr = fmtOverlayClock(d, spanMs <= 30 * 60 * 1000);
        const datePrefix =
          spanMs >= 24 * 3600 * 1000
            ? `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} `
            : '';
        const hitIncident = incidentOverlay.visibleSpans.find(
          (sp) => ts >= sp.clippedStart && ts <= sp.clippedEnd
        );
        const hitIncidentHtml = hitIncident
          ? (() => {
              const hm = healthStateMeta(hitIncident.state);
              const hc = hitIncident.color || healthStateColor(hitIncident.state, isLightTheme);
              const od = new Date(hitIncident.origStartMs);
              const ot = `${String(od.getHours()).padStart(2, '0')}:${String(od.getMinutes()).padStart(2, '0')}`;
              return `<div style="display:inline-flex;align-items:center;gap:4px;font-size:9.5px;font-weight:600;color:${hc};margin-bottom:2px"><span style="width:5px;height:5px;border-radius:99px;background:${hc};display:inline-block"></span><span>${escapeHtml(hm.label)} · 始于 ${escapeHtml(ot)}</span></div>`;
            })()
          : '';
        const header = `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:9.5px;opacity:.68;margin-bottom:3px"><span>${escapeHtml(datePrefix + timeStr)}</span><span>${escapeHtml(metricTag)}</span></div>${hitIncidentHtml}`;

        const enriched = arr.map((it: any) => {
          const orig = rawLookup.get(`${it.seriesName}|${ts}`);
          const shown = orig !== undefined ? orig : it.value?.[1];
          const numVal = typeof shown === 'number' && Number.isFinite(shown) ? shown : Number.POSITIVE_INFINITY;
          return { it, orig, shown, numVal };
        });
        enriched.sort((a, b) => a.numVal - b.numVal);

        const rows = enriched.map(({ it, orig, shown }) => {
          const lossInfo = lossLookup.get(`${it.seriesName}|${ts}`);
          const clipped = cap !== null && orig !== undefined && orig > cap;
          const dispName = fullLabelBySeries.get(it.seriesName) || it.seriesName || '';
          const isPinned = pinnedBySeries.get(it.seriesName);
          const baseCol = baseColorBySeries.get(it.seriesName) || it.color || '#38bdf8';
          const dotCol =
            lossInfo && lossInfo.lossPct > 0
              ? darkenColorForLoss(baseCol, lossInfo.lossPct, isLightTheme)
              : baseCol;
          const isSupLine = Boolean(suppressedBySeries.get(it.seriesName));
          const lossBadgeColor = isSupLine
            ? isLightTheme
              ? '#64748b'
              : '#94a3b8'
            : lossInfo && lossInfo.lossPct >= 40
              ? isLightTheme
                ? '#e11d48'
                : '#fb7185'
              : isLightTheme
                ? '#b45309'
                : '#fbbf24';
          const lossBadge =
            lossInfo && lossInfo.lossPct > 0
              ? ` <span style="color:${lossBadgeColor};font-size:9.5px;font-weight:${isSupLine ? 500 : 700}">· PLR ${lossInfo.lossPct >= 10 ? lossInfo.lossPct.toFixed(0) : lossInfo.lossPct.toFixed(1)}%</span>`
              : '';
          const valStr =
            typeof shown === 'number' && Number.isFinite(shown)
              ? `${shown.toFixed(1)}ms`
              : '超时';
          return `<div style="display:flex;align-items:center;justify-content:space-between;gap:10px;line-height:1.42;font-size:10.5px">
            <span style="display:inline-flex;align-items:center;gap:4.5px;min-width:0;overflow:hidden">
              <span style="width:6.5px;height:6.5px;border-radius:99px;background:${dotCol};display:inline-block;flex-shrink:0"></span>
              <span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${isPinned ? '<span style="opacity:.72;font-size:9px">[固定]</span> ' : ''}${escapeHtml(dispName)}</span>
            </span>
            <span style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-variant-numeric:tabular-nums;font-weight:600;white-space:nowrap;flex-shrink:0">${valStr}${clipped ? `<span style="color:${isLightTheme ? '#b45309' : '#fbbf24'};font-size:9px"> ↑</span>` : ''}${lossBadge}</span>
          </div>`;
        });
        return header + rows.join('');
      },
    },
    legend: {
      show: false,
      selected: Object.fromEntries(
        lines.map((l, idx) => [compactMeta[idx].seriesName, !hiddenKeys.has(l.key)])
      ),
    },
    grid: { left: isMobile ? 42 : 52, right: baselineAxisGutter(resolvedBaselineP50Ms, cap, isMobile ? 10 : 18), top: hasIncidentVisual ? 18 : 14, bottom: 26 },
    xAxis: {
      type: 'time',
      min: fromMs,
      max: toMs,
      axisLine: { lineStyle: { color: splitLineColor } },
      axisTick: { show: false },
      axisLabel: {
        color: axisColor,
        fontSize: 10,
        formatter: (val: number) => {
          const d = new Date(val);
          if (spanMs >= 24 * 3600 * 1000) {
            return `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
          }
          return fmtOverlayClock(d, spanMs <= 30 * 60 * 1000);
        },
      },
      splitLine: { show: false },
    },
    yAxis: {
      type: 'value',
      scale: cap === null,
      ...(resolvedBaselineP50Ms
        ? {
            min: (v: { min: number; max: number }) => {
              const upper = cap !== null ? Math.min(v.max, cap) : v.max;
              let baseMin = v.min;
              if (
                resolvedBaselineP50Ms < baseMin &&
                (cap === null || resolvedBaselineP50Ms <= cap) &&
                upper / resolvedBaselineP50Ms <= 8
              ) {
                baseMin = resolvedBaselineP50Ms;
              }
              const pad = Math.max(1, (upper - baseMin) * 0.1);
              return Math.max(0, Math.floor((baseMin - pad) * 10) / 10);
            },
          }
        : {}),
      max: cap !== null ? cap : undefined,
      axisLabel: { color: axisColor, fontSize: 10, formatter: '{value} ms' },
      splitLine: { lineStyle: { color: splitLineColor } },
    },
    series,
  };

  return {
    option,
    clipInfo,
    legendEntries,
    hasAnyLoss,
    lossDepthRamp,
    baselineP50Ms: resolvedBaselineP50Ms,
  };
}

export interface ChinaISPOverlayChartProps {
  lines: SmokePingLineItem[];
  fromMs: number;
  toMs: number;
  metricStat: 'p50' | 'p95' | 'max';
  lightTheme?: boolean;
  height?: number;
  fullscreenTitle?: string;
  fullscreenSubtitle?: string;
  /** 可选外部受控削峰百分比（0-100）；未传则内部自管理 */
  peakClip?: number;
  onPeakClipChange?: (v: number) => void;
  onTimeRangeSelect?: (fromMs: number, toMs: number) => void;
  /** 可选：后端权威异常区段（同时自动合并各可见 SmokePingLineItem.incidents；无异常零开销） */
  incidents?: ReadonlyArray<ChartIncidentAnnotation>;
  /** 可选：后端 24h 去污染稳健基线 P50（ms） */
  baselineP50Ms?: number;
  /** 外层卡片表面材质：card 与烟雾图/散点图/直方图统一为 hm-chart-card，plain 保持透明裸容器 */
  surface?: 'card' | 'plain';
  /** 鼠标悬停/离开图例或单线卡片时回调对应曲线 key（用于与地图路径联动高亮） */
  onHoverLineKey?: (key: string | null) => void;
  onHiddenKeysChange?: (keys: ReadonlySet<string>) => void;
}

/**
 * 统一的四网多线同屏叠加纯折线图（管理端与游客端共用）：
 * - 隐藏烟雾，仅绘制清晰锐利的多色折线；
 * - 支持跨源已固定（pinned）线路同屏对比，图例支持点击显隐与取消固定；
 * - 内置自适应半透明毛玻璃排序 Tooltip、滑动削峰与全屏查看。
 */
const ChinaISPOverlayChartInner: React.FC<ChinaISPOverlayChartProps> = ({
  lines,
  fromMs,
  toMs,
  metricStat,
  lightTheme: lightThemeProp,
  height,
  fullscreenTitle = '四网延迟同屏叠加对比',
  fullscreenSubtitle,
  peakClip: controlledPeakClip,
  onPeakClipChange,
  onTimeRangeSelect,
  incidents,
  baselineP50Ms,
  surface = 'card',
  onHoverLineKey,
  onHiddenKeysChange,
}) => {
  const isMobile = useIsMobile();
  const isDark = useIsDarkTheme();
  const isLightTheme = typeof lightThemeProp === 'boolean' ? lightThemeProp : !isDark;

  const [innerPeakClip, setInnerPeakClip] = useState(0);
  const peakClip = controlledPeakClip !== undefined ? controlledPeakClip : innerPeakClip;
  const setPeakClip = onPeakClipChange ?? setInnerPeakClip;
  const deferredPeakClip = useDeferredValue(peakClip);

  const [hiddenKeys, setHiddenKeys] = useState<Set<string>>(() => new Set());
  useEffect(() => { onHiddenKeysChange?.(hiddenKeys); }, [hiddenKeys, onHiddenKeysChange]);
  useEffect(() => () => onHiddenKeysChange?.(new Set()), [onHiddenKeysChange]);
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false);

  useEffect(() => {
    const valid = new Set(lines.map((l) => l.key));
    setHiddenKeys((prev) => {
      if (prev.size === 0) return prev;
      let changed = false;
      const next = new Set<string>();
      for (const k of prev) {
        if (valid.has(k)) next.add(k);
        else changed = true;
      }
      return changed ? next : prev;
    });
  }, [lines]);

  const toggleLegendKey = useCallback((key: string) => {
    setHiddenKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }, []);

  const built = useMemo(
    () =>
      buildMultiLineOverlayChart({
        lines,
        hiddenKeys,
        fromMs,
        toMs,
        metricStat,
        peakClip: deferredPeakClip,
        isMobile,
        isLightTheme,
        incidents,
        baselineP50Ms,
      }),
    [lines, hiddenKeys, fromMs, toMs, metricStat, deferredPeakClip, isMobile, isLightTheme, incidents, baselineP50Ms]
  );

  const chartH = height ?? (isMobile ? 230 : 330);

  const singleVisibleKey = useMemo(() => {
    const visible = lines.filter((l) => !hiddenKeys.has(l.key));
    return visible.length === 1 ? visible[0].key : null;
  }, [lines, hiddenKeys]);

  return (
    <div
      data-export-chart-card="overlay"
      data-export-title={fullscreenTitle || '叠加折线延迟对比'}
      data-export-summary={fullscreenSubtitle || undefined}
      data-export-legend={JSON.stringify(
        built.legendEntries
          .filter((e) => !e.hidden)
          .map((e) => ({ label: e.tag ? `${e.shortLabel} (${e.tag})` : e.shortLabel, color: e.color })),
      )}
      onMouseEnter={onHoverLineKey && singleVisibleKey ? () => onHoverLineKey(singleVisibleKey) : undefined}
      onMouseLeave={onHoverLineKey ? () => onHoverLineKey(null) : undefined}
      className={
        surface === 'card'
          ? `hm-chart-card p-3.5 sm:p-4 space-y-2.5 transition-colors duration-150 ${
              onHoverLineKey && singleVisibleKey ? 'hover:border-hm-accent/35' : ''
            }`
          : 'space-y-2.5'
      }
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <CompactChartLegend
          items={built.legendEntries}
          onToggleKey={toggleLegendKey}
          onHoverKey={onHoverLineKey}
          className="flex-1 min-w-0"
        />
        {isMobile ? (
          <GlassButton
            size="sm"
            material={peakClip > 0 ? 'tinted' : 'clear'}
            onClick={() => setMobileMenuOpen(true)}
            aria-label="叠加图削峰选项"
            icon={<MoreHorizontal />}
            iconPosition="end"
            className={
              peakClip > 0
                ? '!px-2.5 hm-primary'
                : '!px-2.5'
            }
          >
            {peakClip > 0 && built.clipInfo.capMs !== null ? (
              <span className="font-mono text-[11px] tabular-nums">
                ≤{built.clipInfo.capMs.toFixed(built.clipInfo.capMs < 20 ? 1 : 0)}ms
              </span>
            ) : (
              <SlidersHorizontal />
            )}
          </GlassButton>
        ) : (
          <div className="shrink-0">
            <PeakClipSlider
              value={peakClip}
              onChange={setPeakClip}
              capMs={built.clipInfo.capMs}
              clippedCount={built.clipInfo.clippedCount}
            />
          </div>
        )}
      </div>

      <EChart
        option={built.option}
        height={chartH}
        allowFullscreen
        fullscreenTitle={fullscreenTitle}
        fullscreenSubtitle={fullscreenSubtitle}
        fullscreenFooter={
          <CompactChartLegend items={built.legendEntries} onToggleKey={toggleLegendKey} />
        }
        onTimeRangeSelect={onTimeRangeSelect}
      />

      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-[10.5px] text-[var(--hm-muted)]">
        <div className="inline-flex flex-wrap items-center gap-x-3 gap-y-1">
          <span>点击图例可单独显隐曲线 · 折线模式已隐藏烟雾</span>
        </div>
        <div className="inline-flex flex-wrap items-center gap-x-2 gap-y-1">
          <span>同色加深 = 丢包</span>
          <div className="inline-flex items-center gap-1.5 font-mono">
            {built.lossDepthRamp.map((col, idx) => (
              <span key={idx} className="inline-flex items-center gap-1 whitespace-nowrap">
                <span
                  className="inline-block w-2.5 h-1.5 rounded-xs"
                  style={{ backgroundColor: col }}
                />
                <span>{OVERLAY_LOSS_TIER_LABELS[idx]}</span>
              </span>
            ))}
          </div>
        </div>
      </div>

      <Sheet
        open={mobileMenuOpen}
        onClose={() => setMobileMenuOpen(false)}
        variant="auto"
        desktop="none"
        title="叠加图削峰设置"
        footer={
          <GlassButton
            size="lg"
            material="tinted"
            onClick={() => setMobileMenuOpen(false)}
            className="w-full hm-primary"
          >
            完成
          </GlassButton>
        }
      >
        <div className="hm-card-subtle p-3.5 space-y-3 text-xs">
          <div className="flex items-center justify-between gap-2">
            <span className="font-semibold text-[var(--hm-text)] inline-flex items-center gap-1.5">
              <SlidersHorizontal className="w-3.5 h-3.5 text-hm-accent" />
              滑动削峰
            </span>
            <StatusPill tone={peakClip > 0 ? 'info' : 'neutral'} className="font-mono text-[11px]">
              {peakClip <= 0
                ? '原貌'
                : built.clipInfo.capMs !== null
                  ? `≤ ${built.clipInfo.capMs.toFixed(built.clipInfo.capMs < 20 ? 1 : 0)}ms`
                  : `${peakClip}%`}
            </StatusPill>
          </div>
          <div className="py-1">
            <RangeSlider
              size="sm"
              label=""
              aria-label="手动削峰上限"
              showValue={false}
              min={0}
              max={100}
              step={2}
              value={peakClip}
              onChange={setPeakClip}
            />
          </div>
        </div>
      </Sheet>
    </div>
  );
};

export const ChinaISPOverlayChart = React.memo(ChinaISPOverlayChartInner);
ChinaISPOverlayChart.displayName = 'ChinaISPOverlayChart';
