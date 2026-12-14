/// <reference types="vite/client" />
import { useEffect, useState } from 'react';
import atlas110mUrl from 'world-atlas/countries-110m.json?url';
import atlas50mUrl from 'world-atlas/countries-50m.json?url';
import { lonLatToVec3 } from './globeMath';
import type {
  PackedWorldAtlasResponse,
  WorldAtlasWorkerRequest,
} from './worldAtlas3D.worker';

/** 预计算到 3D 单位球面的闭合陆地环（含 O(1) 背面剔除包围球） */
export interface GlobeLandRing {
  /** 扁平 [x0, y0, z0, x1, y1, z1, ...] */
  xyz: Float32Array;
  count: number;
  /** 包围球单位中心向量 */
  cx: number;
  cy: number;
  cz: number;
  /** 包围球最大角半径的 sin 值（用于快速判定整环是否完全在背面） */
  sinRadius: number;
  /** cos(π/2 + maxAngle) = -sin(maxAngle)，当 dot(center, camDir) < cullDot 时整环必在背面 */
  cullDot: number;
  /** 南极洲在 50m TopoJSON 含 ±180° 极点切缝，仅填充冰白不描边避免假经线 */
  isAntarctica?: boolean;
}

export type WorldAtlasDetail = '50m' | '110m';

export interface GlobeAtlasData {
  detail: WorldAtlasDetail;
  rings: GlobeLandRing[];
  /** 经纬网缓存（每条为扁平 [x0,y0,z0,...]） */
  graticules: Float32Array[];
}

const cachedAtlases: Partial<Record<WorldAtlasDetail, GlobeAtlasData>> = {};
const loadPromises: Partial<Record<WorldAtlasDetail, Promise<GlobeAtlasData | null>>> = {};
let sharedGraticules: Float32Array[] | null = null;
let nextWorkerReqId = 0;

function buildRing3D(coords: number[][]): GlobeLandRing | null {
  if (!Array.isArray(coords) || coords.length < 4) return null;
  // 去掉末尾与起点重复的点再按索引循环，保证闭合边无零长退化
  let n = coords.length;
  const first = coords[0];
  const last = coords[n - 1];
  if (first && last && first[0] === last[0] && first[1] === last[1]) {
    n--;
  }
  if (n < 3) return null;

  const xyz = new Float32Array(n * 3);
  let sx = 0;
  let sy = 0;
  let sz = 0;
  for (let i = 0; i < n; i++) {
    const lon = Number(coords[i]?.[0] ?? 0);
    const lat = Number(coords[i]?.[1] ?? 0);
    const v = lonLatToVec3(lon, lat);
    xyz[i * 3] = v[0];
    xyz[i * 3 + 1] = v[1];
    xyz[i * 3 + 2] = v[2];
    sx += v[0];
    sy += v[1];
    sz += v[2];
  }
  const sLen = Math.hypot(sx, sy, sz);
  if (sLen < 1e-6) {
    // 极大环跨整个半球，不做背面剔除
    return { xyz, count: n, cx: 0, cy: 1, cz: 0, sinRadius: 1, cullDot: -1.1 };
  }
  const cx = sx / sLen;
  const cy = sy / sLen;
  const cz = sz / sLen;

  let minDot = 1;
  for (let i = 0; i < n; i++) {
    const d = xyz[i * 3] * cx + xyz[i * 3 + 1] * cy + xyz[i * 3 + 2] * cz;
    if (d < minDot) minDot = d;
  }
  const maxAngle = Math.acos(Math.max(-1, Math.min(1, minDot)));
  // 若角半径 >= 90° 则不剔除
  const sinRadius = maxAngle >= Math.PI * 0.49 ? 1 : Math.sin(maxAngle);
  const cullDot = maxAngle >= Math.PI * 0.49 ? -1.1 : -sinRadius - 0.02;
  return { xyz, count: n, cx, cy, cz, sinRadius, cullDot };
}

function buildGraticules(): Float32Array[] {
  const lines: Float32Array[] = [];
  // 纬线：-60°, -30°, 0° (赤道), +30°, +60°
  for (const lat of [-60, -30, 0, 30, 60]) {
    const steps = 120;
    const arr = new Float32Array((steps + 1) * 3);
    for (let i = 0; i <= steps; i++) {
      const lon = -180 + (360 * i) / steps;
      const v = lonLatToVec3(lon, lat);
      arr[i * 3] = v[0];
      arr[i * 3 + 1] = v[1];
      arr[i * 3 + 2] = v[2];
    }
    lines.push(arr);
  }
  // 经线：每 30° 一条（含 ±180° 国际日期变更线）
  for (let lon = -180; lon < 180; lon += 30) {
    const steps = 72;
    const arr = new Float32Array((steps + 1) * 3);
    for (let i = 0; i <= steps; i++) {
      const lat = -84 + (168 * i) / steps;
      const v = lonLatToVec3(lon, lat);
      arr[i * 3] = v[0];
      arr[i * 3 + 1] = v[1];
      arr[i * 3 + 2] = v[2];
    }
    lines.push(arr);
  }
  return lines;
}

class AtlasWorkerNetworkError extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'AtlasWorkerNetworkError';
  }
}

function getSharedGraticules(): Float32Array[] {
  if (!sharedGraticules) {
    sharedGraticules = buildGraticules();
  }
  return sharedGraticules;
}

function resolveAtlasAssetUrl(detail: WorldAtlasDetail): string {
  const raw = detail === '110m' ? atlas110mUrl : atlas50mUrl;
  const base = typeof globalThis.location?.href === 'string' ? globalThis.location.href : '';
  if (!base) return raw;
  try {
    return new URL(raw, base).href;
  } catch {
    return raw;
  }
}

function unpackWorldAtlasPayload(
  detail: WorldAtlasDetail,
  payload: Extract<PackedWorldAtlasResponse, { ok: true }>
): GlobeAtlasData {
  const ringCount = payload.counts.length;
  const rings: GlobeLandRing[] = new Array(ringCount);
  const vertBuf = payload.vertices.buffer;
  const baseByteOffset = payload.vertices.byteOffset;
  let floatOffset = 0;

  for (let i = 0; i < ringCount; i++) {
    const count = payload.counts[i];
    const len = count * 3;
    // 直接切片共享零拷贝移交过来的底层 ArrayBuffer，避免逐环复制
    const xyz = new Float32Array(
      vertBuf,
      baseByteOffset + floatOffset * Float32Array.BYTES_PER_ELEMENT,
      len
    );
    floatOffset += len;
    const b = i * 5;
    const ring: GlobeLandRing = {
      xyz,
      count,
      cx: payload.bounds[b],
      cy: payload.bounds[b + 1],
      cz: payload.bounds[b + 2],
      sinRadius: payload.bounds[b + 3],
      cullDot: payload.bounds[b + 4],
    };
    if ((payload.flags[i] & 1) !== 0) {
      ring.isAntarctica = true;
    }
    rings[i] = ring;
  }

  return { detail, rings, graticules: getSharedGraticules() };
}

function loadWorldAtlasInWorker(detail: WorldAtlasDetail, url: string): Promise<GlobeAtlasData> {
  if (typeof Worker === 'undefined') {
    return Promise.reject(new Error('Web Worker unavailable'));
  }
  return new Promise<GlobeAtlasData>((resolve, reject) => {
    let worker: Worker;
    try {
      worker = new Worker(new URL('./worldAtlas3D.worker.ts', import.meta.url), {
        type: 'module',
      });
    } catch (err) {
      reject(err);
      return;
    }

    const reqId = ++nextWorkerReqId;
    let settled = false;
    const cleanup = () => {
      worker.onmessage = null;
      worker.onerror = null;
      worker.onmessageerror = null;
      // 解码完成后立即销毁一次性 Worker，回收 50m JSON/GeoJSON 解析产生的临时堆内存
      worker.terminate();
    };

    worker.onmessage = (event: MessageEvent<PackedWorldAtlasResponse>) => {
      const msg = event.data;
      if (!msg || msg.id !== reqId || settled) return;
      settled = true;
      cleanup();
      if (msg.ok) {
        resolve(unpackWorldAtlasPayload(detail, msg));
      } else if (msg.stage === 'network') {
        reject(new AtlasWorkerNetworkError(msg.error || 'atlas fetch failed'));
      } else {
        reject(new Error(msg.error || 'atlas worker decode failed'));
      }
    };

    worker.onerror = (event: ErrorEvent) => {
      if (settled) return;
      settled = true;
      cleanup();
      reject(new Error(event.message || 'atlas worker error'));
    };

    worker.onmessageerror = () => {
      if (settled) return;
      settled = true;
      cleanup();
      reject(new Error('atlas worker message deserialization failed'));
    };

    try {
      const req: WorldAtlasWorkerRequest = { id: reqId, detail, url };
      worker.postMessage(req);
    } catch (err) {
      if (!settled) {
        settled = true;
        cleanup();
        reject(err);
      }
    }
  });
}

async function loadWorldAtlasOnMainThread(
  detail: WorldAtlasDetail,
  url: string
): Promise<GlobeAtlasData> {
  const [topoMod, resp] = await Promise.all([
    import('topojson-client'),
    fetch(url, { credentials: 'same-origin' }),
  ]);
  if (!resp.ok) {
    throw new Error(`HTTP ${resp.status}`);
  }
  const topo = await resp.json();
  const fc = topoMod.feature(topo, topo.objects.countries) as any;
  const rings: GlobeLandRing[] = [];
  for (const f of fc.features || []) {
    const isAnt = String(f?.id) === '010' || f?.properties?.name === 'Antarctica';
    const geom = f?.geometry;
    if (!geom) continue;
    if (geom.type === 'Polygon') {
      const outer = geom.coordinates?.[0];
      const r = outer ? buildRing3D(outer) : null;
      if (r) {
        if (isAnt) r.isAntarctica = true;
        rings.push(r);
      }
    } else if (geom.type === 'MultiPolygon') {
      for (const poly of geom.coordinates || []) {
        const outer = poly?.[0];
        const r = outer ? buildRing3D(outer) : null;
        if (r) {
          if (isAnt) r.isAntarctica = true;
          rings.push(r);
        }
      }
    }
  }
  return { detail, rings, graticules: getSharedGraticules() };
}

/**
 * 异步按需拉取 world-atlas（50m 高清 / 110m 轻量小球）并在独立 Web Worker 中解码预编译为
 * 紧凑 3D 单位球 Float32Array 环后零拷贝移交主线程；Worker 用完即 terminate() 释放临时内存，
 * 若当前环境不支持 Worker 或 Worker 启动/解码异常则自动回退到主线程按需拉取与解码。
 */
export function ensureWorldAtlas3DLoaded(detail: WorldAtlasDetail = '50m'): Promise<GlobeAtlasData | null> {
  const hit = cachedAtlases[detail];
  if (hit) return Promise.resolve(hit);
  const pending = loadPromises[detail];
  if (pending) return pending;

  const url = resolveAtlasAssetUrl(detail);
  const p = loadWorldAtlasInWorker(detail, url)
    .catch((err) => {
      if (err instanceof AtlasWorkerNetworkError) {
        throw err;
      }
      return loadWorldAtlasOnMainThread(detail, url);
    })
    .then((built) => {
      const existing = cachedAtlases[detail];
      if (existing) return existing;
      cachedAtlases[detail] = built;
      delete loadPromises[detail];
      return built;
    })
    .catch(() => {
      delete loadPromises[detail];
      return null;
    });

  loadPromises[detail] = p;
  return p;
}

export function useWorldAtlas3D(detail: WorldAtlasDetail = '50m'): {
  atlas: GlobeAtlasData | null;
  ready: boolean;
  failed: boolean;
  retry: () => void;
} {
  const [atlas, setAtlas] = useState<GlobeAtlasData | null>(() => cachedAtlases[detail] ?? null);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const hit = cachedAtlases[detail];
    if (hit) {
      setAtlas(hit);
      setFailed(false);
      return;
    }
    let alive = true;
    setFailed(false);
    ensureWorldAtlas3DLoaded(detail).then((data) => {
      if (!alive) return;
      if (data) {
        setAtlas(data);
        setFailed(false);
      } else {
        setFailed(true);
      }
    });
    return () => {
      alive = false;
    };
  }, [detail, attempt]);

  return {
    atlas,
    ready: atlas !== null,
    failed,
    retry: () => setAttempt((n) => n + 1),
  };
}
