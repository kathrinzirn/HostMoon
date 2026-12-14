// 动态均匀采样延迟散点算法

export type ScatterDensityMode = 'compact' | 'normal' | 'fullscreen';

export interface LatencyScatterSample {
  ts: number;
  rtt: number;
  loss: number;
}

export interface LatencyScatterInputPoint {
  ts: number;
  valid: boolean;
  loss: number;
  rawOk: number[];
  meanMs: number | null;
  minMs: number | null;
  maxMs: number | null;
}

function normalizeDensityMode(modeOrCompact: ScatterDensityMode | boolean): ScatterDensityMode {
  if (typeof modeOrCompact === 'boolean') {
    return modeOrCompact ? 'compact' : 'normal';
  }
  return modeOrCompact;
}

/**
 * 根据总原始点数与显示密度模式动态计算均匀采样目标数：
 * - compact（多图并排）：<= 1000 全量保留；超过后平滑增长，上限 2200；
 * - normal（常规单图）：<= 2400 全量保留；超过后平滑增长，上限 5000；
 * - fullscreen（全屏精看）：<= 10000 全量零丢弃保留；超过后平滑增长，上限 24000。
 */
export function computeDynamicScatterTarget(
  totalPoints: number,
  modeOrCompact: ScatterDensityMode | boolean = 'normal'
): number {
  if (totalPoints <= 0) return 0;
  const mode = normalizeDensityMode(modeOrCompact);
  const cfg =
    mode === 'fullscreen'
      ? { base: 10000, cap: 24000, coeff: 65 }
      : mode === 'compact'
        ? { base: 1000, cap: 2200, coeff: 14 }
        : { base: 2400, cap: 5000, coeff: 24 };
  if (totalPoints <= cfg.base) return totalPoints;
  return Math.min(totalPoints, cfg.cap, Math.round(cfg.base + Math.sqrt(totalPoints - cfg.base) * cfg.coeff));
}

export interface ScatterClipRange {
  minMs: number;
  maxMs: number;
}

export function normalizeScatterClipRange(
  range?: ScatterClipRange | null
): ScatterClipRange | null {
  if (!range) return null;
  if (!Number.isFinite(range.minMs) || !Number.isFinite(range.maxMs)) return null;
  if (range.maxMs <= range.minMs || range.maxMs <= 0) return null;
  return { minMs: Math.max(0, range.minMs), maxMs: range.maxMs };
}

/** 结合直方图框选削峰区间与可选削峰滑杆上限，求散点过滤的有效 [minMs, maxMs] 边界 */
export function resolveEffectiveScatterBounds(
  capMs: number | null,
  clipRange: ScatterClipRange | null
): { minMs: number | null; maxMs: number | null } {
  const norm = normalizeScatterClipRange(clipRange);
  if (!norm) {
    return { minMs: null, maxMs: capMs };
  }
  const maxMs =
    capMs !== null && Number.isFinite(capMs) && capMs > norm.minMs
      ? Math.min(capMs, norm.maxMs)
      : norm.maxMs;
  return { minMs: norm.minMs, maxMs };
}

/** 基于削峰过滤后的实际剩余散点自动计算紧致 Y 轴上下界（无残留点时退回框选区间本身） */
export function computeScatterClippedYBounds(
  samples: ReadonlyArray<LatencyScatterSample>,
  clipRange: ScatterClipRange
): { min: number; max: number } {
  let sMin = Infinity;
  let sMax = -Infinity;
  for (let i = 0; i < samples.length; i++) {
    const v = samples[i].rtt;
    if (!Number.isFinite(v)) continue;
    if (v < sMin) sMin = v;
    if (v > sMax) sMax = v;
  }
  if (!Number.isFinite(sMin) || !Number.isFinite(sMax)) {
    return {
      min: Math.max(0, Math.floor(clipRange.minMs * 10) / 10),
      max: Math.ceil(clipRange.maxMs * 10) / 10,
    };
  }
  const span = Math.max(0.5, sMax - sMin);
  const pad = Math.max(0.4, span * 0.1);
  return {
    min: Math.max(0, Math.floor((sMin - pad) * 10) / 10),
    max: Math.ceil((sMax + pad) * 10) / 10,
  };
}

/**
 * 对原始单包延迟执行无偏均匀采样（保留原始分布）：
 * - 对每轮探测的原始子包做确定性轮转后再等步长抽样，杜绝步长与每轮包数整除造成路径偏采样；
 * - 同轮内子包做微小时序展开（<= stepMs*0.35 且 <= 3000ms），避免竖线堆叠掩盖延迟差异。
 * - 当传入 minMs / capMs 时先剔除区间外的被削峰采样点，再将采样配额全部分配给保留区间内的点。
 */
export function sampleUniformLatencyScatter(
  points: ReadonlyArray<LatencyScatterInputPoint>,
  stepMs: number,
  modeOrCompact: ScatterDensityMode | boolean = 'normal',
  capMs: number | null = null,
  minMs: number | null = null
): { samples: LatencyScatterSample[]; totalRaw: number } {
  const all: LatencyScatterSample[] = [];
  const spreadMs = Math.min(Math.max(0, stepMs * 0.35), 3000);

  for (let r = 0; r < points.length; r++) {
    const p = points[r];
    if (!p.valid) continue;
    if (p.rawOk.length > 0) {
      const k = p.rawOk.length;
      const rot = (r * 7) % k;
      for (let j = 0; j < k; j++) {
        const rtt = p.rawOk[(j + rot) % k];
        if (minMs !== null && rtt < minMs) continue;
        if (capMs !== null && rtt > capMs) continue;
        const ts = k > 1 ? Math.round(p.ts + (j / k) * spreadMs) : p.ts;
        all.push({ ts, rtt: Number(rtt.toFixed(2)), loss: p.loss });
      }
    } else if (p.meanMs !== null) {
      const fallback = [p.minMs, p.meanMs, p.maxMs].filter(
        (v): v is number =>
          v !== null &&
          Number.isFinite(v) &&
          (minMs === null || v >= minMs) &&
          (capMs === null || v <= capMs)
      );
      for (let j = 0; j < fallback.length; j++) {
        all.push({ ts: p.ts, rtt: Number(fallback[j].toFixed(2)), loss: p.loss });
      }
    }
  }

  const totalRaw = all.length;
  const target = computeDynamicScatterTarget(totalRaw, modeOrCompact);
  if (totalRaw <= target) {
    return { samples: all, totalRaw };
  }
  const step = totalRaw / target;
  const sampled: LatencyScatterSample[] = new Array(target);
  for (let i = 0; i < target; i++) {
    const idx = Math.min(totalRaw - 1, Math.floor((i + 0.5) * step));
    sampled[i] = all[idx];
  }
  return { samples: sampled, totalRaw };
}

/** Use an absolute round timestamp as the seed, so sliding a window never changes a retained packet. */
export function sampleLiveLatencyDots(
  points: ReadonlyArray<LatencyScatterInputPoint>,
  expectedRounds: number,
  dotBudget: number,
  capMs: number | null,
  minMs: number | null = null,
  smoke = false
): { samples: LatencyScatterSample[]; totalRaw: number } {
  const samples: LatencyScatterSample[] = [];
  const quota = dotBudget / Math.max(1, expectedRounds);
  let totalRaw = 0;
  for (const point of points) {
    if (!point.valid) continue;
    const packets = (point.rawOk.length || smoke) ? point.rawOk :
      [point.minMs, point.meanMs, point.maxMs].filter((v): v is number => v !== null && Number.isFinite(v));
    const n = packets.length;
    for (const value of packets) {
      if ((minMs === null || value >= minMs) && (capMs === null || value <= capMs)) totalRaw++;
    }
    if (!n) continue;

    // Mix adjacent millisecond timestamps before selecting both the quota remainder and packet phase.
    let hash = Math.imul(point.ts ^ (point.ts >>> 16), 0x45d9f3b);
    hash = Math.imul(hash ^ (hash >>> 16), 0x45d9f3b);
    hash = (hash ^ (hash >>> 16)) >>> 0;
    const count = Math.min(n, Math.floor(quota + hash / 0x100000000));
    const offset = hash % n;
    for (let i = 0; i < count; i++) {
      const index = (offset + Math.floor(i * n / count)) % n;
      const value = packets[index];
      if ((minMs !== null && value < minMs) || (capMs !== null && value > capMs)) continue;
      const spread = smoke ? 0 : Math.round(index * 1500 / n);
      samples.push({ ts: point.ts + spread, rtt: Number(value.toFixed(2)), loss: point.loss });
    }
  }
  return { samples, totalRaw };
}
