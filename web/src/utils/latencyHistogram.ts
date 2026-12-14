// 智能延迟直方图分桶（改良 Freedman-Diaconis 稳健准则）与离群空横轴智能收缩引擎

export type HistogramBucketMode = 'auto' | '0.5' | '1' | '2' | '5' | '10' | '20';

export interface HistogramClipRange {
  minMs: number;
  maxMs: number;
}

export interface HistogramInputSeries {
  key: string;
  values: number[]; // 已按升序排列的合法正数 RTT（ms）
  fromRaw: boolean;
}

export interface HistogramBinSlot {
  kind: 'bin';
  binIdx: number;
  startMs: number;
  endMs: number;
  label: string;
  axisTick: string;
  counts: number[];
  pcts: number[];
}

export interface HistogramGapSlot {
  kind: 'gap';
  gapStartMs: number;
  gapEndMs: number;
  omittedBins: number;
  label: string;
  axisTick: string;
}

export type HistogramSlot = HistogramBinSlot | HistogramGapSlot;

export interface SmartHistogramResult {
  slots: HistogramSlot[];
  bucketSize: number;
  autoSelected: boolean;
  clippedCount: number;
  appliedClipRange: HistogramClipRange | null;
  compressedGapCount: number;
  totalOmittedBins: number;
  seriesData: Array<{
    key: string;
    counts: Array<number | null>;
    pcts: Array<number | null>;
  }>;
}

/**
 * 将用户在直方图横轴槽位上的拖拽范围换算为精确延迟保留区间（ms）：
 * - 支持任意方向拖拽（从左向右或从右向左）；
 * - 若左端从最左侧首槽起步，则 `minMs` 归零，语义为「保留 ≤ maxMs，削去右侧长尾」；
 * - 若从中间起拖，则精确保留 `[minMs, maxMs]` 区间以聚焦核心峰群。
 */
export function resolveDragClipRange(
  slots: ReadonlyArray<HistogramSlot>,
  rawStartIdx: number,
  rawEndIdx: number
): HistogramClipRange | null {
  if (slots.length === 0) return null;
  const clampIdx = (i: number) => Math.max(0, Math.min(slots.length - 1, Math.round(i)));
  const a = clampIdx(rawStartIdx);
  const b = clampIdx(rawEndIdx);
  const loIdx = Math.min(a, b);
  const hiIdx = Math.max(a, b);
  const loSlot = slots[loIdx];
  const hiSlot = slots[hiIdx];
  const minMs = loIdx === 0 ? 0 : loSlot.kind === 'bin' ? loSlot.startMs : loSlot.gapStartMs;
  const maxMs = hiSlot.kind === 'bin' ? hiSlot.endMs : hiSlot.gapEndMs;
  if (!Number.isFinite(minMs) || !Number.isFinite(maxMs) || maxMs <= minMs) return null;
  return {
    minMs: Math.round(minMs * 1000) / 1000,
    maxMs: Math.round(maxMs * 1000) / 1000,
  };
}

// 人类友好的 1-2-2.5-5 十进刻度候选桶宽（ms）
const NICE_BUCKET_STEPS = [0.1, 0.2, 0.25, 0.5, 1, 2, 2.5, 5, 10, 20, 25, 50, 100, 200, 500];

export function histQuantile(sorted: ReadonlyArray<number>, q: number): number {
  if (sorted.length === 0) return 0;
  const clamped = Math.min(1, Math.max(0, q));
  const idx = Math.min(sorted.length - 1, Math.max(0, Math.ceil(sorted.length * clamped) - 1));
  return sorted[idx];
}

export function fmtBucketEdge(v: number): string {
  const rounded = Math.round(v * 100) / 100;
  if (Math.abs(rounded - Math.round(rounded)) < 1e-6) {
    return String(Math.round(rounded));
  }
  return Number(rounded.toFixed(2)).toString();
}

function snapToNiceBucketSize(raw: number, minAllowed: number): number {
  const target = Math.max(minAllowed, raw);
  for (let i = 0; i < NICE_BUCKET_STEPS.length; i++) {
    const step = NICE_BUCKET_STEPS[i];
    if (step >= target) {
      // 若前一个候选也在合理区间内且更接近 target（几何均值比较），选更贴近的一档
      if (i > 0 && NICE_BUCKET_STEPS[i - 1] >= minAllowed) {
        const prev = NICE_BUCKET_STEPS[i - 1];
        if (target / prev < step / target) return prev;
      }
      return step;
    }
  }
  return Math.ceil(target / 100) * 100;
}

/**
 * 改良 Freedman-Diaconis 稳健智能分桶算法：
 * 1. 对每条线路独立提取核心分布特征（IQR 与 P02~P98 有效核心跨度），彻底免疫极端长尾毛刺；
 * 2. 多线路并排时取各线局部尺度特征而非跨线路总间距，防止不同地域线路拉爆桶宽导致内部双峰合并；
 * 3. 使用 FD 公式 h = 2 * IQR / n^(1/3) 估算最优分辨力，并以目标核心桶数区间钳制后吸附到人类友好步长。
 */
export function selectSmartBucketSize(
  seriesList: ReadonlyArray<HistogramInputSeries>,
  options?: { fullscreen?: boolean; clipOutliers?: boolean }
): number {
  const fullscreen = Boolean(options?.fullscreen);
  const targetMinCoreBins = fullscreen ? 26 : 18;
  const targetMaxCoreBins = fullscreen ? 76 : 48;

  const perLineFD: number[] = [];
  const perLineCoreSpans: number[] = [];
  let anyRaw = false;

  const allVals: number[] = [];
  for (const s of seriesList) {
    if (s.values.length === 0) continue;
    if (s.fromRaw) anyRaw = true;
    for (const v of s.values) allVals.push(v);

    const n = s.values.length;
    const p02 = histQuantile(s.values, 0.02);
    const p05 = histQuantile(s.values, 0.05);
    const p25 = histQuantile(s.values, 0.25);
    const p75 = histQuantile(s.values, 0.75);
    const p95 = histQuantile(s.values, 0.95);
    const p98 = histQuantile(s.values, 0.98);

    const iqr = Math.max(0, p75 - p25);
    const span90 = Math.max(0, p95 - p05);
    const coreSpan = Math.max(0.2, p98 - p02);
    perLineCoreSpans.push(coreSpan);

    // 若 IQR 过小（例如 80% 点极度集中），回退到 P95-P05 等效标准尺度
    const robustSpread = iqr >= 0.05 ? iqr : Math.max(span90 / 2.56, coreSpan / 6);
    const nEff = Math.min(n, fullscreen ? 24000 : 12000);
    // 系数 1.85 比经典 2.0 略精细 8%，更适合识别延迟分布中的窄峰
    const hFD = (1.85 * robustSpread) / Math.cbrt(Math.max(8, nEff));
    if (Number.isFinite(hFD) && hFD > 0) {
      perLineFD.push(hFD);
    }
  }

  if (allVals.length === 0) return 2;
  allVals.sort((a, b) => a - b);

  // 全局核心跨度（单线时即该线 P98-P02；多线时取合并核心跨度与单线核心跨度之和的较小值）
  const globalCoreSpan = Math.max(0.2, histQuantile(allVals, 0.98) - histQuantile(allVals, 0.02));
  const sumLineCoreSpans = perLineCoreSpans.reduce((a, b) => a + b, 0);
  // 收缩空轴时，两条远距离线路（如 30ms 与 180ms）中间大片空轴会被折叠，真正占宽的是各线核心跨度之和
  const effectiveVisibleCoreSpan =
    seriesList.length > 1 ? Math.min(globalCoreSpan, Math.max(sumLineCoreSpans * 1.15, 1)) : globalCoreSpan;

  // 若全为非原始粗桶降级数据，保护最小桶宽不低于 1ms 避免产生伪精细空隙
  const minAllowed = anyRaw ? 0.1 : 1;

  // 多线取中位偏精细的 FD 估算，单线直接取其 FD 估算
  perLineFD.sort((a, b) => a - b);
  const baseFD =
    perLineFD.length > 0
      ? perLineFD[Math.floor((perLineFD.length - 1) * 0.35)]
      : effectiveVisibleCoreSpan / 32;

  // 钳制到核心分布视觉最佳桶数范围内
  const hMin = effectiveVisibleCoreSpan / targetMaxCoreBins;
  const hMax = effectiveVisibleCoreSpan / targetMinCoreBins;
  const clamped = Math.min(Math.max(baseFD, hMin), Math.max(hMin, hMax));

  return snapToNiceBucketSize(clamped, minAllowed);
}

/**
 * 构建智能延迟直方图：
 * - 支持自动稳健分桶与手动桶宽；
 * - 支持可选长尾过滤（过滤 > P99.5 极端毛刺）；
 * - 支持空横轴智能收缩：当离群远桶之间存在大片连续空桶（> gapThreshold）时，
 *   自动插入显式 `gap` 断口槽收缩空轴，在完整保留远端离群分布的同时保持核心区高分辨力。
 */
export function buildSmartHistogram(
  seriesList: ReadonlyArray<HistogramInputSeries>,
  options: {
    bucketMode: HistogramBucketMode;
    clipOutliers: boolean;
    compressGaps: boolean;
    fullscreen?: boolean;
    manualClipRange?: HistogramClipRange | null;
  }
): SmartHistogramResult {
  const { bucketMode, clipOutliers, compressGaps, fullscreen = false, manualClipRange = null } = options;

  const allVals: number[] = [];
  for (const s of seriesList) {
    for (const v of s.values) allVals.push(v);
  }
  if (allVals.length === 0) {
    return {
      slots: [],
      bucketSize: 2,
      autoSelected: bucketMode === 'auto',
      clippedCount: 0,
      appliedClipRange: null,
      compressedGapCount: 0,
      totalOmittedBins: 0,
      seriesData: [],
    };
  }
  allVals.sort((a, b) => a - b);

  const hasValidManualRange =
    clipOutliers &&
    manualClipRange !== null &&
    Number.isFinite(manualClipRange.minMs) &&
    Number.isFinite(manualClipRange.maxMs) &&
    manualClipRange.maxMs > manualClipRange.minMs &&
    manualClipRange.maxMs > 0;

  const appliedClipRange: HistogramClipRange | null = hasValidManualRange
    ? { minMs: Math.max(0, manualClipRange!.minMs), maxMs: manualClipRange!.maxMs }
    : null;

  const loRaw = allVals[0];
  const hiRaw = allVals[allVals.length - 1];
  const p995 = histQuantile(allVals, 0.995);
  const autoClipCutoff = !appliedClipRange && clipOutliers && hiRaw > p995 * 1.35 && p995 > loRaw ? p995 : null;

  // 若启用手动削峰区间，按聚焦区间内样本重算自动分桶步长，让局部峰群分辨力同步细化
  const seriesForSizing: ReadonlyArray<HistogramInputSeries> = appliedClipRange
    ? seriesList.map((s) => ({
        ...s,
        values: s.values.filter((v) => v >= appliedClipRange.minMs && v <= appliedClipRange.maxMs),
      }))
    : seriesList;

  const bucketSize =
    bucketMode === 'auto'
      ? selectSmartBucketSize(
          seriesForSizing.some((s) => s.values.length > 0) ? seriesForSizing : seriesList,
          { fullscreen, clipOutliers }
        )
      : Math.max(0.1, Number(bucketMode) || 2);

  // 稀疏分桶：使用整数桶序号 binIdx = floor(v / bucketSize)，天然对齐友好刻度且 O(N) 无空数组爆内存风险
  const invSize = 1 / bucketSize;
  const binMap = new Map<number, number[]>();
  const seriesCount = seriesList.length;
  let clippedCount = 0;

  for (let sIdx = 0; sIdx < seriesCount; sIdx++) {
    const vals = seriesList[sIdx].values;
    for (let i = 0; i < vals.length; i++) {
      const v = vals[i];
      if (appliedClipRange) {
        if (v < appliedClipRange.minMs || v > appliedClipRange.maxMs) {
          clippedCount++;
          continue;
        }
      } else if (autoClipCutoff !== null && v > autoClipCutoff) {
        clippedCount++;
        continue;
      }
      const binIdx = Math.max(0, Math.floor((v + 1e-9) * invSize));
      let arr = binMap.get(binIdx);
      if (!arr) {
        arr = new Array<number>(seriesCount).fill(0);
        binMap.set(binIdx, arr);
      }
      arr[sIdx]++;
    }
  }

  const nonEmptyIndices = Array.from(binMap.keys()).sort((a, b) => a - b);
  if (nonEmptyIndices.length === 0) {
    return {
      slots: [],
      bucketSize,
      autoSelected: bucketMode === 'auto',
      clippedCount,
      appliedClipRange,
      compressedGapCount: 0,
      totalOmittedBins: 0,
      seriesData: [],
    };
  }

  // 上限保护：常规最多约 76 槽，全屏最多约 120 槽
  const maxSlots = fullscreen ? 120 : 76;
  // 连续空桶超过该阈值即执行横轴收缩（保留局部 1~4/6 个自然空隙，只折叠真正的远距离断层）
  const gapThreshold = compressGaps ? (fullscreen ? 6 : 4) : Number.POSITIVE_INFINITY;

  const slots: HistogramSlot[] = [];
  let compressedGapCount = 0;
  let totalOmittedBins = 0;

  const pushBin = (binIdx: number) => {
    const startMs = Math.round(binIdx * bucketSize * 1000) / 1000;
    const endMs = Math.round((binIdx + 1) * bucketSize * 1000) / 1000;
    const counts = binMap.get(binIdx) ?? new Array<number>(seriesCount).fill(0);
    const pcts = counts.map((c, sIdx) => {
      const total = seriesList[sIdx].values.length || 1;
      return Number(((c * 100) / total).toFixed(2));
    });
    const aStr = fmtBucketEdge(startMs);
    const bStr = fmtBucketEdge(endMs);
    slots.push({
      kind: 'bin',
      binIdx,
      startMs,
      endMs,
      label: `${aStr}~${bStr}`,
      axisTick: `${aStr}`,
      counts,
      pcts,
    });
  };

  // 如果不开空轴收缩且跨度巨大（如手动选了 0.5ms 却有 800ms 尖峰），裁剪上界以保护渲染性能
  if (!compressGaps) {
    const firstIdx = nonEmptyIndices[0];
    const lastIdx = Math.min(nonEmptyIndices[nonEmptyIndices.length - 1], firstIdx + maxSlots - 1);
    for (const bIdx of nonEmptyIndices) {
      if (bIdx > lastIdx) {
        const arr = binMap.get(bIdx);
        if (arr) {
          for (const c of arr) clippedCount += c;
        }
      }
    }
    for (let idx = firstIdx; idx <= lastIdx; idx++) {
      pushBin(idx);
    }
  } else {
    // 开启空轴收缩：自然保留近邻小空隙，遇到大片空白区时插入显式 `gap` 断口槽
    for (let i = 0; i < nonEmptyIndices.length; i++) {
      const curIdx = nonEmptyIndices[i];
      if (i > 0) {
        const prevIdx = nonEmptyIndices[i - 1];
        const gapBins = curIdx - prevIdx - 1;
        if (gapBins > 0) {
          if (gapBins > gapThreshold) {
            const gapStartMs = Math.round((prevIdx + 1) * bucketSize * 1000) / 1000;
            const gapEndMs = Math.round(curIdx * bucketSize * 1000) / 1000;
            slots.push({
              kind: 'gap',
              gapStartMs,
              gapEndMs,
              omittedBins: gapBins,
              label: `${fmtBucketEdge(gapStartMs)}~${fmtBucketEdge(gapEndMs)}`,
              axisTick: '⋯',
            });
            compressedGapCount++;
            totalOmittedBins += gapBins;
          } else {
            for (let emptyIdx = prevIdx + 1; emptyIdx < curIdx; emptyIdx++) {
              if (slots.length >= maxSlots - 2) break;
              pushBin(emptyIdx);
            }
          }
        }
      }
      // 若极其零散的远端离散毛刺撑满槽位上限，将剩余尾部样本归拢并标注折叠计数，保证横轴始终舒展可读
      if (slots.length >= maxSlots) {
        for (let rem = i; rem < nonEmptyIndices.length; rem++) {
          const arr = binMap.get(nonEmptyIndices[rem]);
          if (arr) {
            for (const c of arr) clippedCount += c;
          }
        }
        break;
      }
      pushBin(curIdx);
    }
    // 防止在槽位截断处留下悬空的末尾断口槽
    while (slots.length > 0 && slots[slots.length - 1].kind === 'gap') {
      const popped = slots.pop() as HistogramGapSlot;
      compressedGapCount = Math.max(0, compressedGapCount - 1);
      totalOmittedBins = Math.max(0, totalOmittedBins - popped.omittedBins);
    }
  }

  const seriesData = seriesList.map((s, sIdx) => ({
    key: s.key,
    counts: slots.map((slot) => (slot.kind === 'bin' ? slot.counts[sIdx] : null)),
    pcts: slots.map((slot) => (slot.kind === 'bin' ? slot.pcts[sIdx] : null)),
  }));

  return {
    slots,
    bucketSize,
    autoSelected: bucketMode === 'auto',
    clippedCount,
    appliedClipRange,
    compressedGapCount,
    totalOmittedBins,
    seriesData,
  };
}
